package evals

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

func TestDraft(t *testing.T) {
	d := Draft{
		ID: "reply-1", Purpose: "Lena's booking must not be called cancelled.", Main: true, Now: "2030-05-17T10:00:00Z",
		Input:    "Is Lena Moser's stay on 2030-06-14 fine? See https://hotel.test/b/991 or mail lena@moser.test, +41 79 555 01 23, ref K7XQ2P9.",
		Observed: "It was cancelled.",
		Context: []turn.ContextHit{
			{Ref: "x", Kind: "conversation", Date: "2030-05-02T09:00:00Z", Title: "owner", Status: "historical", Excerpt: "Lena confirmed K7XQ2P9 on 14.06.2030 with lena@moser.test."},
			{Ref: "y", Kind: "people", Date: "2030-05-02T09:00:00Z", Title: "Lena Moser", Excerpt: "private profile"},
		},
		Reply: "Yes, Lena confirmed it.", Contains: []string{"confirmed"}, Exclude: []string{"cancelled"},
		Replace: map[string]string{"Lena": "Mira", "Lena Moser": "Mira Holm"},
	}
	built, err := d.Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	text := string(built.JSON)
	for _, private := range []string{"Lena", "Moser", "hotel.test", "555", "K7XQ2P9", "profile"} {
		if strings.Contains(text, private) {
			t.Error("kept", private)
		}
	}
	// The same booking keeps one stand-in, and dates stay readable.
	if strings.Count(text, "REF-") != 2 || !strings.Contains(text, "2030-06-14") || !strings.Contains(text, "14.06.2030") || !strings.Contains(text, "Mira Holm") {
		t.Error("lost the meaning", text)
	}
	if built.Lenient {
		t.Error("the original reply does not pass this case")
	}
	path := filepath.Join(t.TempDir(), "case.json")
	if err := os.WriteFile(path, built.JSON, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Run(t.Context(), Config{Suite: filepath.Dir(path), Repeat: 1}, &bytes.Buffer{}); err != nil {
		t.Fatal("not a loadable case", err)
	}
	d.Contains, d.Exclude = []string{"it"}, nil
	if built, err = d.Build(t.Context()); err != nil || !built.Lenient {
		t.Error("did not notice a case the original reply passes", err)
	}
	d.Contains = []string{"refund"}
	if _, err = d.Build(t.Context()); err == nil {
		t.Error("accepted a wanted reply that fails its own case")
	}

	missed, err := Draft{ID: "update-1", Purpose: "A cut-off today interrupts.", Now: "2030-05-17T10:00:00Z", Input: "Choose a room by 12:00 or call 0041795550123.", Decision: "notify"}.Build(t.Context())
	if err != nil || strings.Contains(string(missed.JSON), "0041795550123") {
		t.Fatal("update", err)
	}
	var c scenario
	if err := json.Unmarshal(missed.JSON, &c); err != nil || c.Mode != "route" || !strings.Contains(c.Owner, "12:00") {
		t.Fatal("wrong update case", err, c.Owner)
	}
}
