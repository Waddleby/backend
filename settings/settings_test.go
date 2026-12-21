package settings

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCatalogAndRotation(t *testing.T) {
	var f File
	e := Entry{Name: "library", URL: "https://example.org/mcp", Tools: []string{"lookup"}, Token: "test-secret"}
	if err := f.Edit("mcp", e, false); err != nil {
		t.Fatal(err)
	}
	path := t.TempDir()
	if err := Save(path, "config", f); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(path, "config"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("configuration must be private")
	}
	got, err := Read[File](path, "config")
	if err != nil {
		t.Fatal(err)
	}
	if err := got.validateServers(); err != nil || len(got.Entries) != 1 || got.Entries[0].Token != e.Token {
		t.Fatal("catalog lost credential")
	}
	if err = got.Edit("mcp", got.Entries[0], true); err != nil || len(got.Entries) != 0 {
		t.Fatal("unlink")
	}
}

func TestSeparateAccountRoutes(t *testing.T) {
	for _, provider := range []string{"github", "notion", "linear", "gmail", "calendar", "drive", "meet", "contacts"} {
		var f File
		for _, label := range []string{"work", "personal"} {
			token := "synthetic-" + label
			if provider == "gmail" || provider == "calendar" || provider == "drive" || provider == "meet" || provider == "contacts" {
				token = `{"client_id":"test","client_secret":"secret","refresh_token":"` + label + `"}`
			}
			if err := f.Edit(provider, Entry{Name: label, Token: token, Write: true}, false); err != nil {
				t.Fatal(provider, err)
			}
		}
		x := f.Entries[0].ID
		if x == "" || x == f.Entries[1].ID {
			t.Fatal("shared account slot", provider)
		}
	}
}
