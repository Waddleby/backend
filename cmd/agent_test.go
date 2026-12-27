package cmd

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/plan"
	"waddleby.local/waddleby/turn"
)

func TestAgentModelSettings(t *testing.T) {
	cleanConfig(t)
	path := filepath.Join(t.TempDir(), "agent.yaml")
	if err := os.WriteFile(path, []byte("models:\n  pip:\n    model: from-file\n    effort: medium\n    speed: priority\n  kite-complex:\n    effort: ultra\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WADDLEBY_MODELS_PIP_EFFORT", "high")
	t.Setenv("WADDLEBY_MODELS_PIP_SPEED", "standard")
	t.Setenv("WADDLEBY_MODELS_KITE_COMPLEX_MODEL", "other")
	root := NewRootCmd()
	a, _, err := root.Find([]string{"agent"})
	if err != nil {
		t.Fatal(err)
	}
	var cfg agentConfig
	a.RunE = func(c *cobra.Command, _ []string) error { return load(c, &cfg) }
	if _, err := execute(t, root, "agent", "--config", path, "--models.pip.speed", "ultrafast"); err != nil {
		t.Fatal(err)
	}
	if err = cfg.Models.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.Models["pip"] != (inference.Preference{Model: "from-file", Effort: "high", Speed: "ultrafast"}) || cfg.Models["kite-complex"] != (inference.Preference{Model: "other", Effort: "ultra"}) {
		t.Fatal("flag/environment/file precedence", cfg.Models)
	}
	if _, err = execute(t, NewRootCmd(), "agent", "--models.pip.effort=invalid"); err == nil || !strings.Contains(err.Error(), "models.pip.effort") {
		t.Fatal("bad settings reached startup", err)
	}
}

// Without consent a scheduled job must stop before it reaches the account.
func TestBackgroundNeedsConsent(t *testing.T) {
	provider := plan.New(t.TempDir())
	defer provider.Close()
	line := []turn.Line{{Author: "owner", Body: "Hello"}}
	for name, r := range map[string]turn.Request{
		"scheduled": {Role: turn.Robin}, "event": {Role: turn.Wren, Connector: true}, "private": {Role: turn.Owl, Private: true},
		"research": {Role: turn.Kite, Research: true}, "callback": {Role: turn.Pip, Interactive: true, Callback: "wake_parent"},
	} {
		r.History = line
		if _, err := agentRunner(agentConfig{}, provider, nil)(t.Context(), r, nil, nil); !errors.Is(err, errBackground) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := agentRunner(agentConfig{Background: true}, provider, nil)(t.Context(), r, nil, nil); err == nil || errors.Is(err, errBackground) {
			t.Errorf("%s with consent: %v", name, err)
		}
	}
	if _, err := agentRunner(agentConfig{}, provider, nil)(t.Context(), turn.Request{Role: turn.Pip, Interactive: true, History: line}, nil, nil); err == nil || errors.Is(err, errBackground) {
		t.Error("a chat needs no background consent", err)
	}
}

func TestVerify(t *testing.T) {
	for _, tc := range []struct {
		name     string
		tools    bool
		proposal string
		err      error
		fail     bool
	}{
		{name: "stream"},
		{name: "feedback", tools: true, proposal: "ask_feedback"},
		{name: "missing", tools: true, fail: true},
		{name: "wrong", tools: true, proposal: "create_task", fail: true},
		{name: "busy", err: turn.ErrBusy, fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			run := func(_ context.Context, r turn.Request, in <-chan turn.Update, emit func(string)) (turn.Answer, error) {
				if r.Interactive == tc.tools || r.Tools != tc.tools || r.Research || in != nil || len(r.History) != 1 || r.History[0].Author != "owner" {
					t.Fatalf("unexpected synthetic request: %+v", r)
				}
				emit("private")
				emit("private preview")
				answer := turn.Answer{Final: "private answer"}
				if tc.proposal != "" {
					answer.Proposals = []agenttools.Proposal{{Tool: tc.proposal, Detail: "private question"}}
				}
				return answer, tc.err
			}
			err := verify(t.Context(), run, tc.tools, &out)
			if (err != nil) != tc.fail || tc.err != nil && !errors.Is(err, tc.err) {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.fail && out.Len() != 0 || !tc.fail && !strings.Contains(out.String(), "2 text updates") || strings.Contains(out.String(), "private") {
				t.Fatalf("unsafe or unexpected verification output: %q", out.String())
			}
		})
	}
}

func TestMCPSecret(t *testing.T) {
	cleanConfig(t)
	t.Setenv("WADDLEBY_MCP_SERVERS", `[{"name":"calendar","url":"https://example.org","tools":["read"],"bearer":true}]`)
	_, err := execute(t, NewRootCmd(), "gateway")
	if err == nil || !strings.Contains(err.Error(), "mcp_calendar") {
		t.Fatalf("expected missing MCP credential, got %v", err)
	}
}
