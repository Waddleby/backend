package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFixtureCommands(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WADDLEBY_SECRETS_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "broker_db"), []byte("\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WADDLEBY_DATABASE_URL", "")
	for _, name := range []string{"doctor", "activity", "replay"} {
		c := newCommand()
		c.SetArgs([]string{name})
		if err := c.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "empty broker password") {
			t.Errorf("%s accepted empty password or failed with unexpected error: %v", name, err)
		}
	}
}
