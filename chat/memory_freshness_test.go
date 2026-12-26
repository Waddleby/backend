package chat

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/telemetry"
	"waddleby.local/waddleby/turn"
)

// Follow a changed fact and a temporary one from the owner's message to later
// recall. The model proposes both. The worker decides what each may touch.
func TestMemoryFreshnessDatabase(t *testing.T) {
	if os.Getenv("WADDLEBY_TEST_DATABASE") != "disposable" {
		t.Skip("deploy/chat-test.sh")
	}
	ctx, db := disposableChat(t)
	zone, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(db, SchedulePolicy{zone: zone, scheduledAI: true, connectorChecks: true}, nil)
	s.Metrics = telemetry.New("worker", io.Discard)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	f := workspaceFixture{t, ctx, s, main}
	notes := func() map[string]Note {
		t.Helper()
		m, err := readMemory(ctx, db, main)
		if err != nil {
			t.Fatal(err)
		}
		all := map[string]Note{}
		for _, n := range m.Notes {
			all[n.Body] = n
		}
		return all
	}
	save := func(change MemoryChange) {
		t.Helper()
		m, err := readMemory(ctx, db, main)
		if err != nil {
			t.Fatal(err)
		}
		change.ChatID, change.Version = main, m.Version
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer rollback(ctx, tx)
		if err = m.apply(ctx, tx, change); err == nil {
			err = tx.Commit(ctx)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	floor := func() (n int64) {
		t.Helper()
		if err := db.QueryRow(ctx, "SELECT context_floor FROM chat_memory WHERE chat_id=$1", main).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// Run one owner message. Read every active work note before answering.
	say := func(text string, propose func(refs map[string]string) []agenttools.Proposal) []string {
		t.Helper()
		var read []string
		j := f.send("", text)
		s.Process(ctx, j, "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			page, err := r.Recall(turn.MemoryQuery{Scope: "global", Category: "work"})
			if err != nil {
				t.Error(err)
			}
			refs := map[string]string{}
			for _, item := range page.Items {
				opened, err := r.Recall(turn.MemoryQuery{Ref: item.Ref})
				if err != nil || len(opened.Items) != 1 {
					t.Error("cannot open note", opened, err)
					continue
				}
				refs[opened.Items[0].Body] = item.Ref
				read = append(read, opened.Items[0].Body)
			}
			return turn.Answer{Final: "Noted.", Proposals: propose(refs)}, nil
		}, nil)
		var state string
		if err := db.QueryRow(ctx, "SELECT state FROM chat_entries WHERE message_id=$1", j.id).Scan(&state); err != nil || state != "completed" {
			t.Fatal("turn", state, err)
		}
		return read
	}
	nothing := func(map[string]string) []agenttools.Proposal { return nil }

	const zurich, bern, basel = "I work from the Zurich office.", "I work from the Bern office.", "I work from the Basel office this week."
	save(MemoryChange{Action: "add", ID: newID(), Body: zurich, Category: "work"})
	save(MemoryChange{Action: "add", ID: newID(), Body: "I commute by train to Zurich.", Category: "travel", origin: "inferred", sources: []string{notes()[zurich].Ref}})
	before := floor()
	say("I changed jobs and work from the Bern office now. Please remember that.", func(refs map[string]string) []agenttools.Proposal {
		return []agenttools.Proposal{{Tool: "save_memory", Section: "about", Detail: bern, Target: refs[zurich]}}
	})
	all := notes()
	if n := all[bern]; n.Origin != "assistant" || n.Category != "work" || n.Disputed || n.Expires != nil {
		t.Fatal("replacement is not active in the same section", n)
	}
	for _, body := range []string{zurich, "I commute by train to Zurich."} {
		if n := all[body]; !n.Disputed || n.Expires == nil || time.Until(*n.Expires) < 29*24*time.Hour {
			t.Fatal("outdated note is still used or already gone", n)
		}
	}
	if floor() != before {
		t.Fatal("a changed fact dropped the conversation")
	}
	if read := say("Where do I work?", nothing); len(read) != 1 || read[0] != bern {
		t.Fatal("recall after the change", read)
	}
	// Removing the paused note must not take its replacement with it.
	save(MemoryChange{Action: "forget", ID: all[zurich].ID})
	if all = notes(); all[bern].Ref == "" || all[zurich].Ref != "" {
		t.Fatal("replacement depends on the outdated note", all)
	}

	last := time.Now().In(zone).AddDate(0, 0, 3)
	say("I'm in the Basel office for three more days. Please remember that.", func(map[string]string) []agenttools.Proposal {
		return []agenttools.Proposal{{Tool: "save_memory", Section: "work", Detail: basel, At: last.Format(time.DateOnly)}}
	})
	end := time.Date(last.Year(), last.Month(), last.Day()+1, 0, 0, 0, 0, zone)
	if n := notes()[basel]; n.Expires == nil || !n.Expires.Equal(end) || n.Disputed || notes()[bern].Disputed {
		t.Fatal("temporary fact", n, end)
	}
	const shorter = "I'm in the Basel office this week."
	save(MemoryChange{Action: "edit", ID: notes()[basel].ID, Body: shorter})
	if n := notes()[shorter]; n.Expires == nil || !n.Expires.Equal(end) {
		t.Fatal("an edit made a temporary note permanent", n)
	}
	save(MemoryChange{Action: "edit", ID: notes()[shorter].ID, Body: basel})
	before = floor()
	if _, err := db.Exec(ctx, "UPDATE memory_records SET expires_at=now()-interval '1 second' WHERE ref=$1", notes()[basel].Ref); err != nil {
		t.Fatal(err)
	}
	if err := s.expireMemory(ctx); err != nil {
		t.Fatal(err)
	}
	if floor() != before {
		t.Fatal("an ended fact dropped the conversation")
	}
	if read := say("And today?", nothing); strings.Join(read, "") != bern {
		t.Fatal("recall after the end date", read)
	}

	// Confirming agrees with the note. Rewording it corrects the conversation.
	const quiet = "I like quiet hotels."
	hotel := newID()
	save(MemoryChange{Action: "add", ID: hotel, Body: quiet, Category: "core", origin: "suggestion", sources: []string{}})
	before = floor()
	save(MemoryChange{Action: "edit", ID: hotel, Body: quiet})
	if n := notes()[quiet]; n.Origin != "owner" || floor() != before {
		t.Fatal("confirming a note dropped the conversation", n, floor(), before)
	}
	save(MemoryChange{Action: "edit", ID: hotel, Body: "I like lively hotels."})
	if floor() == before {
		t.Fatal("a corrected note kept the old conversation")
	}

	// Comparing a new note shows similar ones without making them its source.
	// Only a note that was shown in this turn can be replaced.
	const lively, rooftop = "I like lively hotels.", "I like hotels with a rooftop."
	const dairy = "No dairy in anything you suggest for dinner."
	save(MemoryChange{Action: "add", ID: newID(), Body: dairy, Category: "general"})
	compare := func(text, body string, replace bool) {
		t.Helper()
		s.Process(ctx, f.send("", text), "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			page, err := r.Recall(turn.MemoryQuery{Scope: "global", Category: "core", Compare: body})
			if err != nil || len(page.Items) != 1 || page.Items[0].Body != lively {
				t.Error("comparison", page, err)
			}
			// One shared word in another section is a coincidence.
			if other, err := r.Recall(turn.MemoryQuery{Scope: "global", Category: "travel", Compare: body}); err != nil || len(other.Items) != 0 {
				t.Error("unrelated comparison", other, err)
			}
			p := agenttools.Proposal{Tool: "save_memory", Section: "lodging", Detail: body}
			if replace && len(page.Items) == 1 {
				p.Target = page.Items[0].Ref
			}
			return turn.Answer{Final: "Noted.", Proposals: []agenttools.Proposal{p}}, nil
		}, nil)
	}
	compare("By the way, I like hotels with a rooftop.", rooftop, false)
	var linked bool
	if err := db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM memory_records WHERE ref=$1 AND sources @> ARRAY[$2::uuid])", notes()[rooftop].Ref, notes()[lively].Ref).Scan(&linked); err != nil || notes()[rooftop].Ref == "" || linked {
		t.Fatal("a comparison became a source", linked, err)
	}
	save(MemoryChange{Action: "forget", ID: notes()[rooftop].ID})
	const calm = "I like calm hotels now."
	compare("Actually I like calm hotels now.", calm, true)
	if all := notes(); all[calm].Disputed || all[calm].Ref == "" || !all[lively].Disputed {
		t.Fatal("compared note was not replaced", all)
	}
	// Any word finds a note, the best one first. A miss names the sections.
	s.Process(ctx, f.send("", "Any dinner ideas?"), "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		page, err := r.Recall(turn.MemoryQuery{Scope: "global", Query: "dinner food rules"})
		if err != nil || len(page.Items) != 1 || page.Items[0].Category != "general" || !strings.Contains(page.Items[0].Body, "dinner") {
			t.Error("search", page, err)
		}
		page, err = r.Recall(turn.MemoryQuery{Scope: "global", Query: "Ernährung"})
		if err != nil || page.Status != "empty" || page.Sections["general"] != 1 {
			t.Error("sections", page, err)
		}
		return turn.Answer{Final: "Lentils."}, nil
	}, nil)

	// A full notebook costs the note, never the answer or an older fact.
	for i := len(notes()); i < maxNotes; i++ {
		save(MemoryChange{Action: "add", ID: newID(), Body: fmt.Sprintf("Spare note %d.", i), Category: "general"})
	}
	const geneva = "I work from the Geneva office."
	say("I moved to the Geneva office. Please remember that.", func(refs map[string]string) []agenttools.Proposal {
		return []agenttools.Proposal{{Tool: "save_memory", Section: "work", Detail: geneva, Target: refs[bern]}, {Tool: "save_memory", Section: "core", Detail: "I like lively hotels."}}
	})
	all = notes()
	if len(all) != maxNotes || all[geneva].Ref != "" || all[bern].Ref == "" || all[bern].Disputed {
		t.Fatal("full notebook changed", len(all), all[geneva], all[bern])
	}
	rows := f.history("")
	last2 := rows[len(rows)-2:]
	if last2[0].Body != "Noted." || last2[0].MemoriesSaved != 0 || !strings.Contains(last2[1].Body, geneva) || strings.Contains(last2[1].Body, "lively") {
		t.Fatal("missing reply or unsaved note", last2)
	}
}
