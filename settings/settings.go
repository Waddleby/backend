// Package settings stores private deployment overrides outside the conversation
// database. Each service mounts only its own volume. Chat is the sole writer
// of the configuration and the adapters publish liveness separately.
package settings

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/daily"
	"waddleby.local/waddleby/connector/discord"
	"waddleby.local/waddleby/connector/t3code"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/settings/records"
)

const Root = records.Root

type Entry struct {
	Watch         *daily.Trip    `json:"watch,omitempty"`
	TravelRev     string         `json:"travelRev,omitempty"`
	Tickets       []daily.Ticket `json:"tickets,omitempty"`
	MatchGuests   bool           `json:"matchGuests,omitzero"`
	OtherContacts bool           `json:"otherContacts,omitzero"`
	Directory     bool           `json:"directory,omitzero"`
	Filters       bool           `json:"filters,omitzero"`
	GrantID       string         `json:"grantId,omitempty"`
	// App is the client chosen for the next sign-in at Google. The grant keeps it, so it is never stored.
	App string `json:"app,omitempty"`
	connector.AccountContext
	Values      Values            `json:"values,omitempty"`
	Credentials map[string]string `json:"credentials,omitempty"`
	Lights      string            `json:"lights,omitempty"`
	Priority    string            `json:"priority,omitempty"`
	Wake        string            `json:"wake,omitempty"`
	Debounce    string            `json:"debounce,omitempty"`
	Cooldown    string            `json:"cooldown,omitempty"`
	Telemetry   string            `json:"telemetry,omitempty"`
	Thresholds  string            `json:"thresholds,omitempty"`
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Token       string            `json:"token,omitempty"`
	URL         string            `json:"url,omitempty"`
	Tools       []string          `json:"tools,omitempty"`
	Include     string            `json:"include,omitempty"`
	Ignore      string            `json:"ignore,omitempty"`
	Controls    string            `json:"controls,omitempty"`
	AllowHTTP   bool              `json:"allowHTTP,omitzero"`
	Write       bool              `json:"write,omitzero"`
	Events      bool              `json:"events,omitzero"`
}
type File struct {
	Rev     string  `json:"rev"`
	Entries []Entry `json:"entries"`
}
type Live struct {
	Form   connector.Form    `json:"form"`
	Ready  map[string]string `json:"ready"`
	Static bool              `json:"static"`
}

func Read[T any](dir, name string) (T, error) { return records.Read[T](dir, name) }
func Save(dir, name string, v any) error      { return records.Save(dir, name, v) }

func Status(dir string) (Live, bool) {
	st, err := os.Stat(filepath.Join(dir, "live"))
	if err != nil || time.Since(st.ModTime()) > 20*time.Second {
		return Live{}, false
	}
	v, err := Read[Live](dir, "live")
	return v, err == nil
}
func (f File) validateServers() error {
	servers := make([]mcpclient.Server, 0, len(f.Entries))
	for _, e := range f.Entries {
		servers = append(servers, mcpclient.Server{Name: e.Name, URL: e.URL, Tools: e.Tools})
	}
	return mcpclient.Validate(servers)
}

var ErrInvalid = errors.New("check the name, permissions, filters and credentials")
var ErrConflict = errors.New("settings changed, refresh and try again")

// Edit requires the revision observed by the owner, including for unlink.
// An existing credential is never reused for a different destination.
func (f *File) Edit(service string, e Entry, remove bool) error {
	if daily.Known(service) && !remove {
		if err := daily.Validate(service, e.Values); err != nil {
			return ErrInvalid
		}
		e.GrantID = rand.Text()
	}
	if e.Token != "" {
		e.GrantID = rand.Text()
	}
	i := slices.IndexFunc(f.Entries, func(old Entry) bool { return old.ID == e.ID })
	switch {
	case remove:
		if i < 0 {
			return ErrConflict
		}
		f.Entries = slices.Delete(f.Entries, i, i+1)
	case e.ID == "":
		// Live devices, watches and history belong to one home.
		if len(f.Entries) >= 8 || service == "homeassistant" && len(f.Entries) > 0 {
			return ErrInvalid
		}
		prefix := service
		if service == "gmail" || service == "calendar" || service == "drive" || service == "meet" || service == "contacts" || service == "tasks" || service == "docs" || service == "sheets" || service == "slides" {
			prefix = "google"
		}
		e.ID = fmt.Sprintf("%s_%x", prefix, randBytes())
		f.Entries = append(f.Entries, e)
	default:
		if i < 0 {
			return ErrConflict
		}
		old := f.Entries[i]
		if e.Token == "" && !daily.Known(service) {
			if old.Token != "" && (e.URL != old.URL || service == "mcp" && !slices.Equal(e.Tools, old.Tools)) {
				return ErrInvalid
			}
			e.Token = old.Token
			e.GrantID = old.GrantID
		}
		f.Entries[i] = e
	}
	if !remove {
		if !e.Valid() || e.Name != strings.TrimSpace(e.Name) || !agenttools.Text(e.Name, 64) || len(e.Token) > 8192 || len(e.URL) > 1024 || strings.ContainsAny(e.Token, "\r\n") || service != "mcp" && !daily.Known(service) && Definition(service).Version != 0 && !slices.Contains([]string{"pending", "login"}, Definition(service).Authorization) && strings.TrimSpace(e.Token) == "" {
			return ErrInvalid
		}
		for _, other := range f.Entries {
			if other.ID != e.ID && (strings.EqualFold(other.Name, e.Name) || e.Token != "" && e.Token == other.Token) {
				return ErrInvalid
			}
		}
		switch service {
		case "discord":
			if e.Token != "" || e.GrantID != "" || len(e.Credentials) != 0 {
				return ErrInvalid
			}
			if _, _, err := discord.PreferencesFor(e.Values); err != nil {
				return ErrInvalid
			}
		case "mcp":
			if err := f.validateServers(); err != nil {
				return ErrInvalid
			}
		case t3code.ID:
			if t3code.Origin(e.URL) == "" || e.Credentials["environment"] == "" {
				return ErrInvalid
			}
		case "homeassistant":
			u, err := url.Parse(e.URL)
			if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "https" && (u.Scheme != "http" || !e.AllowHTTP) {
				return ErrInvalid
			}
		default:
			if Definition(service).Version == 0 {
				if !connector.ValidName(service) || len(service) > 15 || e.Values == nil {
					return ErrInvalid
				}
				break
			}

		}
	}
	f.Rev = rand.Text()
	return nil
}
func randBytes() []byte { var b [8]byte; rand.Read(b[:]); return b[:] }
