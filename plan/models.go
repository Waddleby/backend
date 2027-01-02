package plan

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/setup"
	"waddleby.local/waddleby/turn"
)

const (
	modelsGroup  = "models"
	deepResearch = "kite-complex"
)

// Models holds the owner's choice of models, next to the registration.
type Models struct {
	dir  string
	mu   sync.Mutex
	file modelFile
}

type modelFile struct {
	Rev    string             `json:"rev"`
	Models inference.Profiles `json:"models"`
}

// SavedModels reads the choice. Variables from before the page count until the
// agent has taken them over.
func SavedModels(dir string, variables inference.Profiles) (*Models, error) {
	dir, err := directory(dir)
	if err != nil {
		return nil, err
	}
	m := &Models{dir: dir}
	if m.file, err = settings.Read[modelFile](dir, modelsGroup); err != nil {
		return nil, err
	}
	if m.file.Rev == "" {
		m.file.Models = chosenOnly(variables)
		return m, m.file.Models.Validate()
	}
	return m, nil
}

// OpenModels also takes over the variables, once.
func OpenModels(dir string, variables inference.Profiles) (*Models, error) {
	m, err := SavedModels(dir, variables)
	if err != nil || len(chosenOnly(variables)) == 0 {
		return m, err
	}
	if m.file.Rev != "" {
		slog.Warn("these settings are on the web page now and no longer read, you can delete them", "settings", "WADDLEBY_MODELS_*")
		return m, nil
	}
	if err := os.MkdirAll(m.dir, 0700); err != nil {
		return nil, err
	}
	slog.Info("took over settings, change them on the web page from now on", "settings", "WADDLEBY_MODELS_*")
	return m, m.save(m.file.Models)
}

func chosenOnly(profiles inference.Profiles) inference.Profiles {
	out := inference.Profiles{}
	for name, p := range profiles {
		if p.Model == "auto" {
			p.Model = ""
		}
		if p.Effort == "auto" {
			p.Effort = ""
		}
		if p != (inference.Preference{}) {
			out[name] = p
		}
	}
	return out
}

func (m *Models) save(models inference.Profiles) error {
	next := modelFile{Rev: rand.Text(), Models: models}
	if err := settings.Save(m.dir, modelsGroup, next); err != nil {
		return err
	}
	m.file = next
	return nil
}

// Profiles returns the current choice. A running turn keeps the one it started with.
func (m *Models) Profiles() inference.Profiles {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.file.Models
}

func (m *Models) Groups(ctx context.Context) ([]setup.Group, error) {
	// Without the plan's list the known models are still a useful choice.
	listed, _ := listed(ctx, m.dir)
	m.mu.Lock()
	defer m.mu.Unlock()
	g := setup.Group{ID: modelsGroup, Section: "models", Title: "Models for each kind of work", Fixed: true, Rev: m.file.Rev, Guide: "settings-guide",
		Description: "The recommended models were compared for each kind of work. A change applies from the next answer.",
		Fields:      []connector.Field{}, Entries: []setup.Entry{}}
	for _, name := range inference.ProfileNames() {
		own := m.file.Models[name]
		work := turn.Role(name).Work()
		if name == deepResearch {
			work = "Combined research"
		}
		best := inference.Recommended(name)
		g.Entries = append(g.Entries, setup.Entry{ID: name, Name: work, Note: "Recommended: " + best.Model + ", " + effortName(best.Effort),
			Values: settings.Values{"model": own.Model, "effort": own.Effort}, Fields: modelFields(name, own, listed)})
	}
	return []setup.Group{g}, nil
}

func modelFields(name string, own inference.Preference, listed []string) []connector.Field {
	models := []connector.Option{{Value: "", Label: "Recommended"}}
	for _, id := range choices(listed) {
		models = append(models, connector.Option{Value: id, Label: id})
	}
	if own.Model != "" && !slices.ContainsFunc(models, func(o connector.Option) bool { return o.Value == own.Model }) {
		models = append(models, connector.Option{Value: own.Model, Label: own.Model + " (not in your plan)"})
	}
	efforts := []connector.Option{{Value: "", Label: "Recommended"}}
	for _, level := range []string{"none", "low", "medium", "high", "xhigh", "max", "default"} {
		efforts = append(efforts, connector.Option{Value: level, Label: effortName(level)})
	}
	if name == deepResearch {
		efforts = append(efforts, connector.Option{Value: "off", Label: "Same as Research and checks"})
	}
	if !slices.ContainsFunc(efforts, func(o connector.Option) bool { return o.Value == own.Effort }) {
		efforts = append(efforts, connector.Option{Value: own.Effort, Label: own.Effort})
	}
	return []connector.Field{{Key: "model", Type: "select", Label: "Model", Options: models}, {Key: "effort", Type: "select", Label: "Thinking", Options: efforts}}
}

// choices lists the models of the plan, or the known ones without it.
func choices(listed []string) []string {
	known := inference.KnownModels()
	if len(listed) == 0 {
		return known
	}
	var out []string
	for _, id := range known {
		if slices.Contains(listed, id) {
			out = append(out, id)
		}
	}
	for _, id := range listed {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

func effortName(level string) string {
	return cmp.Or(map[string]string{"none": "no thinking", "xhigh": "very high", "max": "maximum", "default": "the model’s default"}[level], level)
}

func (m *Models) Change(_ context.Context, in setup.Change) setup.Reply {
	m.mu.Lock()
	defer m.mu.Unlock()
	if in.Rev != m.file.Rev {
		return setup.Conflict
	}
	model, _ := in.Values["model"].(string)
	effort, _ := in.Values["effort"].(string)
	if in.Group != modelsGroup || in.Action != "save" || !slices.Contains(inference.ProfileNames(), in.ID) {
		return setup.Reply{Problem: "Unknown settings. Reload the page."}
	}
	next := inference.Profiles{}
	for name, p := range m.file.Models {
		if name != in.ID {
			next[name] = p
		}
	}
	if own := (inference.Preference{Model: model, Effort: effort}); own != (inference.Preference{}) {
		next[in.ID] = own
	}
	if err := next.Validate(); err != nil {
		if e, ok := errors.AsType[inference.EffortError](err); ok {
			return setup.Reply{Problem: e.Hint()}
		}
		return setup.Reply{Problem: "This model and thinking level don’t work together."}
	}
	if m.save(next) != nil {
		return setup.Reply{Problem: "Couldn’t save this. Try again."}
	}
	return setup.Reply{}
}

// listed asks the plan which models it has.
func listed(ctx context.Context, dir string) ([]string, error) {
	var a connection
	// Turns wait for this lock, so the request happens after it.
	if err := withAccount(ctx, dir, false, func(v *connection, path string) error {
		err := v.authorize(ctx, path)
		a = *v
		return err
	}); err != nil {
		return nil, err
	}
	// The settings page waits for this.
	ctx, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	return a.models(ctx)
}

func directory(dir string) (string, error) {
	if dir == "" {
		root, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(root, "Waddleby", "PlanProbe")
	}
	if !filepath.IsAbs(dir) {
		return "", errors.New("plan directory must be absolute")
	}
	return dir, nil
}
