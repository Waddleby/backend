package t3code

import (
	"os"
	"testing"
)

// Reads a real server without changing it. Approve a read-only sign-in on an
// isolated one, for example `t3 serve --base-dir` with an empty folder.
func TestLive(t *testing.T) {
	address, token := os.Getenv("WADDLEBY_TEST_T3_URL"), os.Getenv("WADDLEBY_TEST_T3_TOKEN")
	if address == "" || token == "" {
		t.Skip("set WADDLEBY_TEST_T3_URL and WADDLEBY_TEST_T3_TOKEN for a disposable server")
	}
	c, err := New(address, token)
	if err != nil {
		t.Fatal(err)
	}
	server, err := c.Server(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	projects, err := c.Projects(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range projects {
		rows, err := c.Threads(t.Context(), p.ID, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			page, err := c.Read(t.Context(), r.ID, 0, 5, 400)
			if err != nil || page.Project != p.ID {
				t.Fatal(page.Project, err)
			}
			card := r.Card("t3code_0123456789abcdef", server.ID, p.Title, page.Runs, page.Said())
			if !card.Valid() {
				t.Errorf("invalid card %+v", card)
			}
			t.Logf("%s · %s · %s", card.Project, card.Title, card.State)
		}
	}
	for _, name := range Events {
		feed, err := c.Poll(t.Context(), name, "")
		if err != nil || feed.Cursor == "" {
			t.Fatal(name, err)
		}
		if again, err := c.Poll(t.Context(), name, feed.Cursor); err != nil || again.Gap {
			t.Fatal(name, again, err)
		}
		if stale, err := c.Poll(t.Context(), name, "old.1"); err != nil || !stale.Gap {
			t.Fatal("a cursor from before a restart must report a gap", stale, err)
		}
	}
	bad, _ := New(address, "nope")
	if _, err := bad.Server(t.Context()); err != ErrSignIn {
		t.Fatal(err)
	}
}
