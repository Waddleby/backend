package sandbox

import (
	"context"
	"encoding/json/v2"
	"time"
)

// Snapshot is the saved output of one successful run. Only the host can
// supply storage, source data and rendered downloads.
type Snapshot struct {
	Storage  map[string]string `json:"storage,omitempty"`
	Download *Download         `json:"download,omitempty"`
	Result
	Sources []any `json:"sources"`
}

// Environment starts a refresh with fresh sources. An interaction reuses
// the displayed sources, so a button press never repeats a connector read.
func (s Snapshot) Environment(now time.Time, action string, input map[string]string) Environment {
	env := Environment{
		Now: now.UTC().Format(time.RFC3339), Action: action,
		State: s.State, Storage: s.Storage,
		Files: []map[string]string{}, Tasks: []map[string]string{}, Commitments: []map[string]string{},
		Input: map[string]string{}, Sources: []any{},
	}
	if env.State == nil {
		env.State = map[string]any{}
	}
	if env.Storage == nil {
		env.Storage = map[string]string{}
	}
	if action != "" {
		env.Input, env.Sources = input, s.Sources
	}
	return env
}

// Preview accepts no live inputs or saved state.
func (p Program) Preview(ctx context.Context, now time.Time) (string, error) {
	env := Snapshot{}.Environment(now, "", nil)
	env.Preview = true
	for range p.Files {
		env.Files = append(env.Files, map[string]string{"name": "", "text": ""})
	}
	for range p.Reads {
		env.Sources = append(env.Sources, map[string]any{})
	}
	result, err := p.Run(ctx, env)
	return result.HTML, err
}

// Encode replaces the guest's export instructions with the rendered file.
func (r Result) Encode(env Environment) ([]byte, error) {
	file, err := r.Export.Render()
	if err != nil {
		return nil, err
	}
	r.Export = nil
	return json.Marshal(Snapshot{Download: file, Storage: env.Storage, Result: r, Sources: env.Sources})
}
