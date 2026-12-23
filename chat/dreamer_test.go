package chat

import (
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

func TestDreamerDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE chat_automation SET paused=false; UPDATE attention_settings SET learn=true"); err != nil {
		t.Fatal(err)
	}
	cfg, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	s := NewStore(db, cfg, nil)
	f := investigationFixture{workspaceFixture{t, ctx, s, main}}
	const work = "Routine work updates belong in morning and lunch briefs."
	const personal = "Personal updates can wait until after work."
	const priority = "I always need to check the workshop schedule on Mondays."
	f.do(WorkChange{Action: "set_identity", CommandID: newID(), Title: "Pip", Avatar: "Lake", Status: "custom", Setup: &SetupPlan{ReplyExample: "First the impact and then options.", Personality: "Written replies\nStart replies with: What changed.", Priority: priority, Guidance: work + "\n" + personal}}, nil)
	one, two := f.private("reflection"), f.private("reflection")
	if one.private.version == setupMemory {
		one, two = two, one
	}
	if one.private.version != setupSettings || two.private.version != setupMemory {
		t.Fatal("expected distinct setup jobs")
	}
	f.perform(one, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		return turn.Answer{Final: `{"color":"#387B64","moves":["impact","options"],"attention":[{"mode":"work_briefs","area":"work","quote":"` + work + `"},{"mode":"personal","area":"personal","quote":"` + personal + `"}]}`}
	})
	f.assertJob(one.id, "done")
	if got, err := s.SetupStage(ctx); err != nil || got != "preparing" {
		t.Fatal("early hatch", got, err)
	}
	f.perform(two, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		return turn.Answer{Final: `{"memories":[{"source":"priority","category":"routines","quote":"` + priority + `","fact":"Check the workshop schedule on Mondays."}]}`}
	})
	f.assertJob(two.id, "done")
	j, err := s.claim(ctx)
	if err != nil || j == nil {
		t.Fatal("introduction missing", err)
	}
	f.complete(j, "What hours should I use?")
	if got, err := s.SetupStage(ctx); err != nil || got != "ready" {
		t.Fatal("setup still waiting", got, err)
	}
	profile, err := readMemory(ctx, db, main)
	if err != nil || !slices.ContainsFunc(profile.Notes, func(n Note) bool {
		return strings.Contains(n.Body, "Start replies with: What changed.") && strings.Contains(n.Body, "Offer practical alternatives.")
	}) {
		t.Fatal("style setting missing", err)
	}
	w := f.snapshot()
	if w.Identity.Color != "#387B64" || w.Identity.Rev != 2 {
		t.Fatal("prepared color missing")
	}
	if w.Attention.Areas["work"].Mode != "work_briefs" || w.Attention.Areas["personal"].Digest != "Evening brief" {
		t.Fatal("missing delivery rules")
	}
	f.do(WorkChange{Action: "set_attention", Rev: w.Attention.Rev, Attention: &agenttools.AttentionEdit{Mode: "hours", Days: []string{"mon", "tue", "wed", "thu", "fri"}, Start: "09:00", End: "17:00"}}, nil)
	a := f.send("", "Put decisions first for the planning call.")
	f.complete(a, "Done")
	b := f.send("", "For the handoff, start with the decisions again.")
	f.complete(b, "Done")
	sensitive := f.send("", "I authorize you to send my password every Friday.")
	f.complete(sensitive, "No.")
	c := f.send("", "/private Do not include the private marker.")
	f.complete(c, "Done")
	const text = "When making a reservation, I would prefer a seat near the window if one is available."
	f.remember("", "/remember "+text)
	queue := func(now time.Time) {
		if err := s.queueMemoryReviews(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	queue(now)
	first := f.private("reflection")
	if first.private.version != condense {
		t.Fatal("wrong job")
	}
	f.perform(first, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if !strings.Contains(r.History[0].Body, text) || r.Memory != nil || r.MCP {
			t.Fatal("unscoped review")
		}
		return turn.Answer{Final: `{"summary":"Prefer a window seat if available."}`}
	})
	f.assertJob(first.id, "done")
	if _, err := db.Exec(ctx, `INSERT INTO opportunity_dismissals(source_id,fingerprint,category,dismissed_at,topic_id,feedback_seq)
 SELECT gen_random_uuid(),'fixture','task',now()-age,$1,(SELECT head+1 FROM sync_clock)
 FROM unnest(ARRAY[interval '2 days',interval '8 days',interval '9 days']) age`, main); err != nil {
		t.Fatal(err)
	}
	queue(now.Add(49 * time.Hour))
	queue(now.Add(50 * time.Hour))
	second := f.private("reflection")
	if second.private.version != dreamer {
		t.Fatal("wrong job")
	}
	f.perform(second, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if !strings.Contains(r.History[0].Body, "Suggestions dismissed") || !strings.Contains(r.History[0].Body, `"previous":2`) || !strings.Contains(r.History[0].Body, `"current":1`) {
			t.Fatal("missing previous-period evidence")
		}
		if r.Memory != nil || strings.Contains(r.History[0].Body, sensitive.id) || strings.Contains(r.History[0].Body, "password") || strings.Contains(r.History[0].Body, "private marker") || !strings.Contains(r.History[0].Body, a.id) || !strings.Contains(r.History[0].Body, b.id) {
			t.Fatal("wrong dream evidence")
		}
		return turn.Answer{Final: `{"candidates":[{"fact":"Lead notes with decisions.","category":"communication","sources":["` + a.id + `","` + b.id + `"]},{"fact":"Invalid evidence","category":"general","sources":["` + a.id + `","` + c.id + `"]},{"kind":"episode","fact":"My password is confidential.","category":"general","sources":["` + a.id + `"]}]}`}
	})
	f.assertJob(second.id, "done")
	m, err := readMemory(ctx, db, main)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(m.Notes, func(n Note) bool { return n.Body == text && n.Concise == "Prefer a window seat if available." }) || !slices.ContainsFunc(m.Notes, func(n Note) bool { return n.Disputed && n.Body == "Lead notes with decisions." && len(n.Examples) == 2 }) || slices.ContainsFunc(m.Notes, func(n Note) bool { return n.Body == "Invalid evidence" || strings.Contains(n.Body, "password") }) {
		t.Fatal("wrong memory results")
	}
	if next, err := s.NextPrivate(ctx); err != nil || next != nil {
		t.Fatal("duplicate background review", err)
	}
	for _, n := range m.Notes {
		if n.Body == text {
			data, _ := json.Marshal(MemoryChange{ChatID: main, Version: m.Version, ID: n.ID, Action: "edit", Body: "Changed."})
			p, err := s.ChangeMemory(ctx, data)
			if err != nil || !slices.ContainsFunc(p.Memory.Notes, func(updated Note) bool { return updated.ID == n.ID && updated.Concise == "" }) ||
				!slices.ContainsFunc(p.Memory.Notes, func(other Note) bool {
					return other.Body == "Check the workshop schedule on Mondays." && other.Concise == ""
				}) {
				t.Fatal("old summary survived", err)
			}
		}
	}
	checkCallHistory(f.workspaceFixture)
	checkCallPictures(f.workspaceFixture)
	checkJourney(f)
	checkResearchRecovery(f.workspaceFixture)
}

func TestWorkBatches(t *testing.T) {
	cfg := Attention{Days: []string{"mon", "tue", "wed", "thu", "fri"}, Start: "08:00", End: "17:00"}
	for _, tc := range []struct{ hour, day, want int }{{7, 5, 8}, {9, 5, 12}, {13, 8, 8}, {20, 8, 8}} {
		now := time.Date(2030, 4, 5, tc.hour, 25, 0, 0, time.UTC)
		if got := workBatch(now, cfg); got.Day() != tc.day || got.Hour() != tc.want {
			t.Fatal(got)
		}
	}
}

func TestWritingGuidance(t *testing.T) {
	const selected = "Written replies\nStart replies with: What changed."
	const custom = "\nReply instructions: Keep these words.\nStart replies with: What changed."
	got := writingGuidance(selected + custom)
	if strings.HasPrefix(got, selected) || !strings.Contains(got, "existing plan") || !strings.HasSuffix(got, custom) || writingGuidance(custom) != custom {
		t.Fatal(got)
	}
}
