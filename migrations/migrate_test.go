package migrations

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestFrozenMigrations(t *testing.T) {
	if manifestErr != nil {
		t.Fatal(manifestErr)
	}
	if Version < 16 {
		t.Fatal("missing activity migration")
	}
	copyFS := make(fstest.MapFS)
	for _, m := range scripts {
		copyFS[m.name] = &fstest.MapFile{Data: []byte(m.sql)}
	}
	sum, err := files.ReadFile("SHA256SUMS")
	if err != nil {
		t.Fatal(err)
	}
	copyFS["SHA256SUMS"] = &fstest.MapFile{Data: sum}
	if _, err := load(copyFS); err != nil {
		t.Fatal(err)
	}
	copyFS["002.sql"].Data = []byte("-- altered")
	if _, err := load(copyFS); err == nil {
		t.Fatal("accepted changed file")
	}
	delete(copyFS, "002.sql")
	if _, err := load(copyFS); err == nil {
		t.Fatal("accepted version gap")
	}
}

func TestMigrationHistory(t *testing.T) {
	if manifestErr != nil {
		t.Fatal(manifestErr)
	}
	var current []applied
	for i := range scripts {
		current = append(current, applied{i + 1, &scripts[i].checksum})
	}
	for _, test := range []struct {
		name  string
		rows  []applied
		valid bool
	}{
		{"empty", nil, false},
		{"bootstrap", []applied{{1, nil}}, true},
		{"upgrade", current[:13], true},
		{"current", current, true},
		{"unrecorded first checksum", []applied{{1, nil}, current[1]}, false},
		{"missing first row", current[1:], false},
		{"gap", []applied{current[0], current[2]}, false},
		{"drift", []applied{current[0], {2, &scripts[0].checksum}}, false},
		{"missing checksum", []applied{current[0], {2, nil}}, false},
		{"newer database", append(current, applied{Version + 1, nil}), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := verify(test.rows)
			if test.name == "newer database" && (err == nil || !strings.Contains(err.Error(), "newer")) {
				t.Fatalf("unhelpful version error: %v", err)
			}
			if (err == nil) != test.valid {
				t.Errorf("verify() error = %v, want valid %v", err, test.valid)
			}
		})
	}
}
