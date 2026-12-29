package evals

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"waddleby.local/waddleby/inference"
)

// A later model meets stored answers of the winner. Changed instructions are
// noticed, and private text never gets into the store.
func TestLaterModelAgainstStoredResults(t *testing.T) {
	home, store := comparison(t, "owl"), t.TempDir()
	var turns atomic.Int64
	first := opened(t, home, func(c combo, id string) (string, error) {
		if c.Model != "gpt-6.3-astra" && strings.HasSuffix(id, "01") {
			return "no", nil
		}
		return "yes", nil
	}, &turns)
	skills, err := inference.LoadSkills("")
	if err != nil {
		t.Fatal(err)
	}
	first.Skills = skills
	for stage := range 4 {
		if err := first.Freeze(t.Context(), stage, ""); err != nil {
			t.Fatal(err)
		}
		if err := first.Run(t.Context(), stage); err != nil {
			t.Fatal(err)
		}
	}
	saving := Saving{Store: store, Archive: t.TempDir(), Run: "2030-01"}
	if err := first.Save(t.Context(), saving); err != nil {
		t.Fatal(err)
	}
	try := func(folder, model, instructions string) (*Later, string) {
		t.Helper()
		var out bytes.Buffer
		l := &Later{Home: folder, Store: store, Model: model, Levels: []string{"low", "medium", "high"}, Credits: []float64{10, 1, 50}, Instructions: instructions, Anchors: 4, Parallel: 2, MaxCredits: 100, Skills: skills, Out: &out}
		if err := l.Prepare(t.Context()); err != nil {
			return nil, err.Error()
		}
		return l, out.String()
	}
	answer := func(good bool) script {
		return func(c combo, _ string) (string, error) {
			if good || c.Model == "gpt-6.3-astra" {
				return "yes", nil
			}
			return "no", nil
		}
	}
	for _, good := range []bool{true, false} {
		l, _ := try(t.TempDir(), "gpt-9-new", "")
		if l == nil {
			t.Fatal("unchanged instructions were refused")
		}
		var again atomic.Int64
		for _, m := range l.roles {
			m.run = opened(t, home, answer(good), &again).run
			m.shared.unit = 1
		}
		var out bytes.Buffer
		l.Out = &out
		if err := l.Compare(t.Context()); err != nil {
			t.Fatal(err)
		}
		repeated := 0
		list, err := readTrials(filepath.Join(l.roles[0].dir, "anchors.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		for range list {
			repeated++
		}
		if old, _ := readTrials(l.roles[0].file(l.roles[0].current())); repeated != 4 || len(old) != 0 {
			t.Errorf("the winner answered %d anchors and %d other cases again", repeated, len(old))
		}
		if table := out.String(); good != strings.Contains(table, "± ") || good == strings.Contains(table, "out: ") {
			t.Errorf("good %t:\n%s", good, table)
		}
		// Only a model that reaches the full set uses up unseen cases.
		data, _ := os.ReadFile(filepath.Join(store, "unseen.json"))
		if !strings.Contains(string(data), "gpt-9-new") {
			t.Error("the use of the unseen cases was not counted")
		}
	}
	// Pretend that one instruction was different when the results were stored.
	path := filepath.Join(store, "results", "2030-01", "manifest.json")
	var v manifest
	if err := readJSON(path, &v); err != nil {
		t.Fatal(err)
	}
	v.Roles["owl"].Prompts["s1-02"] = promptHash{"old", "old"}
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if l, problem := try(t.TempDir(), "gpt-9-new", ""); l != nil || !strings.Contains(problem, "frozen") || !strings.Contains(problem, "current") {
		t.Error("a changed instruction went unnoticed:", problem)
	}
	if l, problem := try(t.TempDir(), "gpt-9-new", "frozen"); l != nil || !strings.Contains(problem, "frozen.sh") {
		t.Error("the current program passed for the frozen one:", problem)
	}
	l, note := try(t.TempDir(), "gpt-9-new", "current")
	if l == nil || !strings.Contains(note, "1 of 34 cases") {
		t.Fatal(note)
	}
	if _, likely, _ := l.Estimate(); likely.credits <= 0 || likely.turns <= 0 {
		t.Errorf("estimated %d turns and %f credits", likely.turns, likely.credits)
	}
	if got := l.roles[0].count(l.roles[0].current(), l.roles[0].stage(1), false); len(got.jobs) != 1 || got.jobs[0].s.ID != "s1-02" {
		t.Errorf("%d cases of the winner run again", len(got.jobs))
	}
	// One private word stops the whole role.
	bad := filepath.Join(home, "sets", "owl", "s2-03.json")
	data, _ = os.ReadFile(bad)
	if err := os.WriteFile(bad, bytes.Replace(data, []byte(`"purpose":"Test"`), []byte(`"purpose":"See /Users/someone/notes"`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	other := opened(t, home, nil, &turns)
	other.Skills = skills
	saving.Store = t.TempDir()
	if err := other.Save(t.Context(), saving); err == nil || !strings.Contains(err.Error(), "local path") {
		t.Error("a local path was stored:", err)
	}
	if files, _ := os.ReadDir(saving.Store); len(files) != 0 {
		t.Error("part of a refused role was stored")
	}
}

func TestPrivateText(t *testing.T) {
	for text, want := range map[string]bool{
		"mia@example.org wrote to info@pool.example": false, "someone@realcompany.com": true, "info@pool-seeland.ch": false,
		"/home/someone/file": true, "the home page /help": false, "key sk-abcdefghijklmnopqrstuvwx": true,
		"-----BEGIN PRIVATE KEY-----": true, "https://bad-lindenau.example/zeiten": false,
	} {
		if got := private([]byte(text), []string{"pool-seeland.ch"}) != ""; got != want {
			t.Errorf("%q: %t", text, got)
		}
	}
}

// The published schema describes every stored field.
func TestStoredFieldsAreDocumented(t *testing.T) {
	data, err := os.ReadFile("models/results.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Defs map[string]struct {
			Properties map[string]any `json:"properties"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]any{"result": storedRun{}, "vote": vote{}, "manifest": manifest{}, "role": manifestRole{}, "answer": trialRecord{}} {
		for _, f := range reflect.VisibleFields(reflect.TypeOf(v)) {
			tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if _, ok := schema.Defs[name].Properties[tag]; tag != "" && !ok {
				t.Errorf("%s.%s is not in the schema", name, tag)
			}
		}
	}
}
