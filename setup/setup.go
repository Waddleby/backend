// Package setup describes the settings of the server that the owner edits on the
// web page. Each service keeps its own, together with the keys only it may read.
// The page draws the forms it gets and knows none of them.
package setup

import (
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/settings"
)

// Group is one form with what was entered into it. It never holds a secret.
type Group struct {
	ID          string `json:"id"`
	Section     string `json:"section"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	// Address is one to copy, such as the callback to register at a provider.
	Address string `json:"address,omitempty"`
	Guide   string `json:"guide,omitempty"` // A page of the public guide.
	// Several entries can be added. Otherwise there is one, or none.
	Several bool              `json:"several,omitzero"`
	Fixed   bool              `json:"fixed,omitzero"` // Its entries can't be added or removed.
	Test    bool              `json:"test,omitzero"`
	Rev     string            `json:"rev"`
	Fields  []connector.Field `json:"fields"`
	Entries []Entry           `json:"entries"`
}

type Entry struct {
	ID     string          `json:"id"`
	Name   string          `json:"name"`
	Note   string          `json:"note,omitempty"`
	Values settings.Values `json:"values"`
	// Kept names the secrets that are saved.
	Kept []string `json:"kept,omitempty"`
	// Fields replace those of the group, if this entry offers other choices.
	Fields []connector.Field `json:"fields,omitempty"`
}

// Change is one action of the owner.
type Change struct {
	Group  string          `json:"group"`
	Rev    string          `json:"rev"`
	Action string          `json:"action"` // save, remove or test
	ID     string          `json:"id,omitempty"`
	Values settings.Values `json:"values,omitempty"`
}

// Reply says how a change went, in words for the owner. It never quotes a secret
// or an answer of a provider.
type Reply struct {
	Problem string `json:"problem,omitempty"`
	Message string `json:"message,omitempty"`
	// Conflict means that the page shows an old state.
	Conflict bool `json:"conflict,omitzero"`
}

// Problem explains a refused change.
type Problem string

func (p Problem) Error() string { return string(p) }

// Source is a service with settings of its own.
type Source interface {
	Groups(context.Context) ([]Group, error)
	Change(context.Context, Change) Reply
}

// Form is a group in a private file, with the code that uses it.
type Form struct {
	Group
	// Check refuses what can't work, before it is saved.
	Check func(settings.Entry) error
	// Try asks the provider once. The entry may not be saved yet.
	Try func(context.Context, settings.Entry) (string, error)
	// Note describes a saved entry, such as the project of an app.
	Note func(settings.Entry) string
}

func (f Form) form() connector.Form {
	fields := f.Fields
	if !slices.ContainsFunc(fields, func(x connector.Field) bool { return x.Key == "name" }) {
		fields = append([]connector.Field{{Key: "name", Type: "text", Label: "Name", Required: true}}, fields...)
	}
	return connector.Form{Version: 1, Name: f.Title, Kind: "connector", Authorization: "direct", Fields: fields}
}

// Files keeps the forms of one service in a directory that only it can read.
type Files struct {
	Dir   string
	Forms []Form
	// Changed runs after every saved change, without the lock.
	Changed func()
	mu      sync.Mutex
}

func (s *Files) read(id string) (settings.File, error) {
	return settings.Read[settings.File](s.Dir, "setup-"+id)
}

// Entries returns what the owner entered, with its secrets.
func (s *Files) Entries(id string) ([]settings.Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.read(id)
	return f.Entries, err
}

// Import takes over settings from before there was a page for them. It happens
// once: what the owner removes later must not come back with the next start.
func (s *Files) Import(id string, variables []string, entries ...settings.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.read(id)
	if err != nil || len(entries) == 0 {
		return err
	}
	if f.Rev != "" {
		slog.Warn("these settings are on the web page now and no longer read, you can delete them", "settings", strings.Join(variables, ", "))
		return nil
	}
	for _, e := range entries {
		if err := f.Edit("setup", e, false); err != nil {
			return err
		}
	}
	slog.Info("took over settings, change them on the web page from now on", "settings", strings.Join(variables, ", "))
	return settings.Save(s.Dir, "setup-"+id, f)
}

func public(form connector.Form, e settings.Entry) (settings.Values, []string) {
	values := settings.Public(form, e)
	delete(values, "id")
	delete(values, "name")
	var kept []string
	for _, f := range form.Fields {
		if Secret(f) && e.Credentials[f.Key] != "" {
			kept = append(kept, f.Key)
		}
	}
	return values, kept
}

// Secret tells which fields never go back to the page.
func Secret(f connector.Field) bool { return f.Type == "secret" || f.Type == "file" }

func (s *Files) Groups(context.Context) ([]Group, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Group
	for _, form := range s.Forms {
		f, err := s.read(form.ID)
		if err != nil {
			return nil, err
		}
		g := form.Group
		g.Rev, g.Test, g.Entries = f.Rev, form.Try != nil, []Entry{}
		for _, e := range f.Entries {
			values, kept := public(form.form(), e)
			entry := Entry{ID: e.ID, Name: e.Name, Values: values, Kept: kept}
			if form.Note != nil {
				entry.Note = form.Note(e)
			}
			g.Entries = append(g.Entries, entry)
		}
		out = append(out, g)
	}
	return out, nil
}

// Conflict means that somebody else was faster, so the page loads again.
var Conflict = Reply{Conflict: true, Problem: "These settings changed elsewhere. Look at them again."}

func (s *Files) Change(ctx context.Context, in Change) Reply {
	i := slices.IndexFunc(s.Forms, func(f Form) bool { return f.ID == in.Group })
	if i < 0 {
		return Reply{Problem: "Unknown settings. Reload the page."}
	}
	form := s.Forms[i]
	s.mu.Lock()
	f, err := s.read(form.ID)
	s.mu.Unlock()
	if err != nil {
		return Reply{Problem: "Couldn’t read these settings."}
	}
	if f.Rev != in.Rev {
		return Conflict
	}
	values := settings.Values{}
	if in.ID != "" {
		values["id"] = in.ID
	}
	remove := in.Action == "remove"
	if !remove {
		maps.Copy(values, in.Values)
		if !form.Several && values["name"] == nil {
			values["name"] = form.Title
		}
		if !form.Several && in.ID == "" && len(f.Entries) > 0 {
			return Conflict
		}
	}
	e, err := settings.Bind("setup", form.form(), values, remove, f.Entries)
	if errors.Is(err, settings.ErrConflict) {
		return Conflict
	}
	if err != nil {
		return Reply{Problem: "Check the fields. An address starts with https:// unless you allow plain HTTP, and a new one needs its key again."}
	}
	if !remove && form.Check != nil {
		if err := form.Check(e); err != nil {
			return explain(err)
		}
	}
	switch in.Action {
	case "test":
		if form.Try == nil {
			return Reply{Problem: "There is no test for this."}
		}
		message, err := form.Try(ctx, e)
		if err != nil {
			return explain(err)
		}
		return Reply{Message: message}
	case "save", "remove":
	default:
		return Reply{Problem: "Unknown action. Reload the page."}
	}
	s.mu.Lock()
	latest, err := s.read(form.ID)
	if err == nil && latest.Rev != in.Rev {
		s.mu.Unlock()
		return Conflict
	}
	if err == nil {
		if err = latest.Edit("setup", e, remove); err == nil {
			err = settings.Save(s.Dir, "setup-"+form.ID, latest)
		} else {
			err = Problem("Use a name that isn’t taken, and at most eight entries.")
		}
	}
	s.mu.Unlock()
	if err != nil {
		return explain(err)
	}
	if s.Changed != nil {
		s.Changed()
	}
	return Reply{}
}

func explain(err error) Reply {
	if p, ok := errors.AsType[Problem](err); ok {
		return Reply{Problem: string(p)}
	}
	return Reply{Problem: "Couldn’t save this. Check the fields and try again."}
}

// Text returns one value or secret of an entry.
func Text(e settings.Entry, key string) string {
	if v, ok := e.Credentials[key]; ok {
		return strings.TrimSpace(v)
	}
	s, _ := e.Values[key].(string)
	return strings.TrimSpace(s)
}

// Imported builds an entry from settings that were files or variables.
func Imported(name string, values settings.Values, secrets map[string]string) settings.Entry {
	maps := map[string]string{}
	for k, v := range secrets {
		if v != "" {
			maps[k] = v
		}
	}
	return settings.Entry{Name: name, Values: values, Credentials: maps}
}

// Lookup reads a variable that is only taken over now.
func Lookup(name string) string { return strings.TrimSpace(os.Getenv(name)) }

// Encode and Decode carry groups and changes between two services.
func Encode(v any) string { b, _ := json.Marshal(v); return string(b) }

func Decode[T any](raw string) (T, error) {
	var v T
	err := json.Unmarshal([]byte(raw), &v)
	return v, err
}

// Asked reaches settings behind a function that takes and returns text.
type Asked func(context.Context, string) string

func (ask Asked) Groups(ctx context.Context) ([]Group, error) {
	return Decode[[]Group](ask(ctx, "setup"))
}

func (ask Asked) Change(ctx context.Context, in Change) Reply {
	out, err := Decode[Reply](ask(ctx, "change-setup "+Encode(in)))
	if err != nil {
		return Reply{Problem: "The service for the models doesn’t answer. Try again."}
	}
	return out
}
