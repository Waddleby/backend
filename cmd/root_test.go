package cmd

import (
	"io"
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

func execute(t *testing.T, root *cobra.Command, args ...string) error {
	t.Helper()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SetArgs(args)
	return root.ExecuteContext(t.Context())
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
		if err := execute(t, NewRootCmd(), args...); err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), tc.value) {
			t.Errorf("%v: got %v, want %s", args, err, tc.want)
		}
	}
}
