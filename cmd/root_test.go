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
		{strings.Repeat("a", 64) + "\n", []string{"--timezone", "Local"}, "TIMEZONE"},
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
