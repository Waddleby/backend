package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func cleanConfig(t *testing.T) {
	t.Helper()
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "WADDLEBY_") {
			name, _, _ := strings.Cut(e, "=")
			t.Setenv(name, "")
		}
	}
	t.Setenv("WADDLEBY_SECRETS_DIR", t.TempDir())
}

func execute(t *testing.T, root *cobra.Command, args ...string) (string, error) {
	t.Helper()
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&output)
	root.SetArgs(args)
	err := root.ExecuteContext(t.Context())
	return output.String(), err
}

func TestRoleConfiguration(t *testing.T) {
	cleanConfig(t)
	file := filepath.Join(t.TempDir(), "roles.yaml")
	if err := os.WriteFile(file, []byte("timezone: UTC\ninteractive-reserved: 2\ninference-max-concurrent: 3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WADDLEBY_CONFIG", file)
	t.Setenv("WADDLEBY_INTERACTIVE_RESERVED", "1")
	t.Setenv("WADDLEBY_INFERENCE_MAX_CONCURRENT", "5")
	for _, tc := range []struct {
		args []string
		want int
	}{
		{[]string{"worker", "--inference-max-concurrent", "7"}, 7},
		{[]string{"worker"}, 5},
	} {
		root := NewRootCmd()
		worker, _, err := root.Find([]string{"worker"})
		if err != nil {
			t.Fatal(err)
		}
		var cfg workerConfig
		worker.RunE = func(c *cobra.Command, _ []string) error { return load(c, &cfg) }
		if out, err := execute(t, root, tc.args...); err != nil {
			t.Fatalf("%v: %v %s", tc.args, err, out)
		}
		if cfg.Total != tc.want || cfg.Reserved != 1 || cfg.Database.Zone != "UTC" || !cfg.Database.ScheduledAI || !cfg.Database.ConnectorChecks || cfg.Database.Connection.Dir != os.Getenv("WADDLEBY_SECRETS_DIR") {
			t.Fatalf("unexpected settings: %+v", cfg)
		}
	}
}

func TestCommands(t *testing.T) {
	cleanConfig(t)
	for _, tc := range []struct {
		args string
		want string
		fail bool
	}{
		{"--version", "waddleby version", false},
		{"homeassistant", "unknown command", true},
		{"plan invalid", "invalid argument", true},
		{"agent --interactive-reserved 0", "unknown flag", true},
		{"api --mode mystery", "unknown flag: --mode", true},
		{"api extra", "unknown command", true},
		{"probe --role other", "expected role", true},
		{"worker --interactive-reserved 4", "fewer than", true},
		{"worker --call-pictures-gb 0", "at least 1", true},
		{"worker --interactive-reserved -1", "fewer than", true},
		{"worker --inference-max-concurrent 33", "between", true},
		{"agent --inference-max-concurrent 0", "between", true},
		{"agent --inference-max-concurrent 1 --nats-url nats://test", "bus_agent", true},
		{"api --mcp-servers xyz", "unknown flag", true},
		{"gateway --mcp-servers xyz", "MCP", true},
		{"gateway --database-url xxx", "unknown flag", true},
		{"gateway --nats-url nats://test", "bus_gateway", true},
		{"verify-agent --nats-url nats://test", "bus_worker", true},
		{"verify-tools --nats-url nats://test", "bus_worker", true},
		{"migrate --database-url dbname=other", "assistant database", true},
	} {
		t.Run(tc.args, func(t *testing.T) {
			out, err := execute(t, NewRootCmd(), strings.Fields(tc.args)...)
			if err != nil {
				out += err.Error()
			}
			if tc.fail != (err != nil) || !strings.Contains(out, tc.want) {
				t.Fatalf("got %q, want %q (failure %v)", out, tc.want, tc.fail)
			}
		})
	}
}

func TestRejectMalformedEnvironment(t *testing.T) {
	cleanConfig(t)
	t.Setenv("WADDLEBY_INFERENCE_MAX_CONCURRENT", "invalid")
	if _, err := execute(t, NewRootCmd(), "worker"); err == nil || !strings.Contains(err.Error(), "decode configuration") {
		t.Fatalf("malformed environment: %v", err)
	}
}

func TestAPIStartupValidation(t *testing.T) {
	cleanConfig(t)
	dir := t.TempDir()
	token := filepath.Join(dir, "chat_token")
	for _, tc := range []struct {
		value string
		flags []string
		want  string
	}{
		{" \n", nil, "empty chat_token"},
		{strings.Repeat("z", 64), nil, "invalid owner token"},
		{strings.Repeat("a", 64) + "\n", []string{"--quiet-hours", "25:00-00:00"}, "QUIET_HOURS"},
		{strings.Repeat("c", 64), nil, "chat_db"},
	} {
		if err := os.WriteFile(token, []byte(tc.value), 0600); err != nil {
			t.Fatal(err)
		}
		args := append([]string{"api", "--secrets-dir", dir}, tc.flags...)
		if _, err := execute(t, NewRootCmd(), args...); err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), tc.value) {
			t.Errorf("%v: got %v, want %s", args, err, tc.want)
		}
	}
}

func TestTriageConfig(t *testing.T) {
	cleanConfig(t)
	t.Setenv("WADDLEBY_WAKE_PATTERNS", "observe")
	t.Setenv("WADDLEBY_TRIAGE_MODE", "shadow")
	t.Setenv("WADDLEBY_TRIAGE_WINDOW", "90s")
	t.Setenv("WADDLEBY_TRIAGE_CONFIDENCE", "0.9")
	t.Setenv("WADDLEBY_BUSY_UPDATES", "adaptive")
	t.Setenv("WADDLEBY_INVESTIGATION_MODE", "history")
	root := NewRootCmd()
	c, _, _ := root.Find([]string{"worker"})
	var cfg workerConfig
	c.RunE = func(cmd *cobra.Command, _ []string) error { return load(cmd, &cfg) }
	if _, err := execute(t, root, "worker", "--triage-monthly-tokens", "50000"); err != nil || cfg.Patterns != "observe" || cfg.Triage != "shadow" || cfg.Window.Seconds() != 90 || cfg.Tokens != 50000 || cfg.Confidence != 0.9 || cfg.Busy != "adaptive" || cfg.Investigations != "history" {
		t.Fatal(cfg, err)
	}
}

func TestMeetEventConfiguration(t *testing.T) {
	cleanConfig(t)
	t.Setenv("WADDLEBY_MEET_EVENTS_TOPIC", "projects/example/topics/meet")
	t.Setenv("WADDLEBY_MEET_EVENTS_SUBSCRIPTION", "projects/example/subscriptions/meet")
	root := NewRootCmd()
	gateway, _, err := root.Find([]string{"gateway"})
	if err != nil {
		t.Fatal(err)
	}
	var cfg gatewayConfig
	gateway.RunE = func(c *cobra.Command, _ []string) error { return load(c, &cfg) }
	if _, err := execute(t, root, "gateway"); err != nil || cfg.MeetEventsTopic != "projects/example/topics/meet" || cfg.MeetEventsSubscription != "projects/example/subscriptions/meet" {
		t.Fatal("missing Meet transport configuration", err)
	}
}

// The callback must be exactly the one registered with Google and Slack.
func TestWebOrigin(t *testing.T) {
	const google, slack = "/oauth/google/callback", "/oauth/slack/callback"
	for _, tc := range []struct{ origin, google, slack, want string }{
		{"", "", "", "http://127.0.0.1:8080"},
		{"https://pip.example.com", "https://pip.example.com" + google, "", "https://pip.example.com"},
		{"", "http://localhost:9000" + google, "http://localhost:9000" + slack, "http://localhost:9000"},
		{"https://pip.example.com", "", "https://old.example.com" + slack, ""},
		{"", "https://a.example.com" + google, "https://b.example.com" + slack, ""},
		{"", "https://pip.example.com/google", "", ""},
	} {
		got, err := gatewayConfig{WebOrigin: tc.origin, GoogleRedirect: tc.google, SlackRedirect: tc.slack}.origin()
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("%+v: got %q, %v", tc, got, err)
		}
	}
}

func TestServiceErrorDetails(t *testing.T) {
	cleanConfig(t)
	for _, tc := range []struct{ args, want string }{
		{"api --bad-flag=private-value", "--help"},
		{"api private-value", "unexpected arguments"},
		{"agent --inference-max-concurrent 0", "--inference-max-concurrent"},
		{"worker --interactive-reserved 4", "--interactive-reserved"},
		{"worker --triage-confidence 0", "--triage-confidence"},
		{"triage --triage-model test --triage-endpoint private-value", "--triage-endpoint"},
		{"triage --triage-model test --triage-endpoint http://8.8.8.8/private-value", "needs HTTPS"},
		// A key without an endpoint must not end up at OpenAI Decisions.
		{"triage", "--triage-endpoint"},
	} {
		if tc.args == "triage" {
			t.Setenv("WADDLEBY_DECISIONS_API_KEY", "private-value")
			t.Setenv("WADDLEBY_TRIAGE_API_KEY", "private-value")
		}
		_, err := execute(t, NewRootCmd(), strings.Fields(tc.args)...)
		if detail := StartupDetail(err); err == nil || !strings.Contains(detail, tc.want) || strings.Contains(detail, "private-value") {
			t.Errorf("expected safe hint about %s, got %q", tc.want, detail)
		}
	}
}
