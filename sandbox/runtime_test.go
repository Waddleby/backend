package sandbox

import (
	"context"
	"encoding/json/v2"
	"os"
	"strings"
	"testing"
	"time"
)

func TestIsolation(t *testing.T) {
	check := func() {
		out, err := execute(t.Context(), `globalThis.secret = (globalThis.secret || 0) + 1; return [secret,typeof process, typeof fetch,typeof document,Number(input.n)+3]`, map[string]any{"input": map[string]string{"n": "4"}})
		if string(out) != `[1,"undefined","undefined","undefined",7]` || err != nil {
			t.Fatalf("%q: %v", out, err)
		}
	}
	check()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Millisecond)
	defer cancel()
	if _, err := execute(ctx, "for(;;){}", map[string]any{}); err == nil || ctx.Err() == nil {
		t.Fatal("loop not interrupted", err)
	}
	if _, err := execute(t.Context(), "return 'x'.repeat(40000)", map[string]any{}); err == nil {
		t.Fatal("oversized result")
	}
	check()
}

func TestProgramBoundary(t *testing.T) {
	for _, unsafe := range []string{`<style/>p{background:url(https://example.invalid)}</style>`, `<script>alert(1)</script>`, `<input type=file>`, `<img src=x>`, `<a href="//invalid">go</a>`, `<p onclick=foo>data</p>`, `<style>@import "bad";</style>`, `<iframe></iframe>`, `<svg onload=alert(1)>`} {
		if _, err := clean(unsafe); err == nil {
			t.Errorf("admitted %s", unsafe)
		}
	}
	if _, err := Parse(Fence + "{\"url\":\"no\"}\nreturn {};\n```"); err == nil {
		t.Fatal("unknown capability")
	}
	p, err := Parse(Fence + "{\"tasks\":true}\nreturn {html:'<p>'+tasks.length+'</p>'};\n```")
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Run(t.Context(), Environment{Tasks: []map[string]string{{"title": "demo"}}})
	if err != nil || got.HTML != "<p>1</p>" {
		t.Fatal(got, err)
	}
}
func TestFollowUpBoard(t *testing.T) {
	raw, err := os.ReadFile("testdata/follow-ups.md")
	if err != nil {
		t.Fatal(err)
	}
	p, err := Parse(string(raw))
	if err != nil || !p.Commitments || p.Tasks || len(p.Reads) != 0 {
		t.Fatal("incorrect manifest", err)
	}
	env := Environment{Action: "owner", State: map[string]any{}, Commitments: []map[string]string{
		{"title": "Confirm <dates>", "waitingOn": "owner", "state": "due"},
		{"title": "Other reply", "waitingOn": "other", "state": "due"},
	}}
	for range 2 {
		result, err := p.Run(t.Context(), env)
		if err != nil || !strings.Contains(result.HTML, "Confirm &lt;dates&gt;") || strings.Contains(result.HTML, "Other reply") {
			t.Fatal("unsafe or incorrect filter", err)
		}
		env.State, env.Action = result.State, ""
	}
}

func TestSavedProgramInteraction(t *testing.T) {
	// A snapshot written before the host moved into this package.
	var saved Snapshot
	if err := json.Unmarshal([]byte(`{"html":"<p>1</p>","storage":{"note":"one"},"sources":["old"],"state":{"name":"Ada"}}`), &saved); err != nil {
		t.Fatal(err)
	}
	input := map[string]string{"text": "private"}
	now := time.Now()
	click := saved.Environment(now, "edit", input)
	if click.Input["text"] != "private" || len(click.Sources) != 1 || click.Sources[0] != "old" {
		t.Fatal("interaction lost displayed inputs")
	}
	refresh := saved.Environment(now, "", input)
	if len(refresh.Input) != 0 || len(refresh.Sources) != 0 || refresh.Storage["note"] != "one" || refresh.State["name"] != "Ada" {
		t.Fatal("refresh reused old inputs or lost state")
	}
	b, err := (Result{HTML: "<p>2</p>", State: refresh.State}).Encode(refresh)
	if err != nil || !strings.Contains(string(b), `"storage":{"note":"one"}`) || strings.Contains(string(b), "private") {
		t.Fatal("invalid persisted output", err)
	}
}
