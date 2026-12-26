package chat

import (
	"context"
	"encoding/json/v2"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/turn"
)

func TestWorkdaysSince(t *testing.T) {
	at := func(day int) time.Time { return time.Date(2026, 12, day, 10, 0, 0, 0, time.UTC) }
	for _, tc := range []struct{ sent, now, want int }{{18, 21, 1}, {18, 23, 3}, {21, 24, 3}, {21, 22, 1}} {
		if got := workdaysSince(at(tc.sent), at(tc.now)); got != tc.want {
			t.Error(tc, got)
		}
	}
}

func TestSentMailDatabase(t *testing.T) {
	if os.Getenv("WADDLEBY_TEST_DATABASE") != "disposable" {
		t.Skip("deploy/chat-test.sh")
	}
	ctx, db := disposableChat(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE chat_automation SET paused=false,initiative='Balanced'")
	// A Wednesday morning, so the weekend rule has a fixed answer.
	now := time.Date(2030, 5, 15, 10, 0, 0, 0, time.UTC)
	s := NewStore(db, SchedulePolicy{clock: func() time.Time { return now }, zone: time.UTC, connectorChecks: true}, nil)
	const google = "google_0123456789abcdef"
	inbox := turn.ToolAccount{ID: google + ".gmail", Principal: "owner", Revision: "r1", Name: "Studio", Service: "gmail", Read: []string{"search_threads"}, Poll: true}
	sent := []turn.SentMail{{Thread: "t1", Message: "m1", To: "Mara Keller", Subject: "Kiln quote", Words: "Could you send the quote?", Sent: now.AddDate(0, 0, -5)}, {Thread: "t3", Message: "m3", To: "Noa", Subject: "Photos", Words: "Aren't they lovely?", Sent: now.AddDate(0, 0, -6)}, {Thread: "t2", Message: "m2", To: "Sam", Subject: "Door code", Words: "Which door?", Sent: now.AddDate(0, 0, -2)}}
	scans, mail := 0, `[]`
	s.Gateway = func(_ context.Context, scope turn.Scope, q turn.ToolQuery) (string, error) {
		switch q.Action {
		case "list_mcp_tools":
			raw, err := json.Marshal([]turn.ToolAccount{inbox})
			return string(raw), err
		case turn.SentPoll:
			if !scope.Scheduled || scope.PollRevision != "r1" {
				t.Error("unscoped scan")
			}
			scans++
			raw, err := json.Marshal(sent)
			return string(raw), err
		}
		return `{"cursor":{"historyId":"100"},"messages":` + mail + `}`, nil
	}
	poll := func() {
		t.Helper()
		if err := s.pollOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	idea := func() (found Opportunity) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			var main string
			err := tx.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main)
			if err == nil {
				found, err = awaitedReply(ctx, tx, now, main)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return found
	}
	poll()
	if scans != 0 {
		t.Fatal("read sent mail without permission to read messages")
	}
	inbox.Read = append(inbox.Read, "get_message")
	poll()
	poll()
	if v := idea(); v.ID != "" {
		t.Fatal("suggested before anything was judged", v)
	}
	f := investigationFixture{workspaceFixture{t, ctx, s, ""}}
	judge := f.private("morning")
	f.perform(judge, turn.Lark, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		body := r.History[0].Body
		if r.Memory != nil || !strings.Contains(body, "Could you send the quote?") || !strings.Contains(body, "lovely") || strings.Contains(body, "Which door?") {
			t.Error("wrong evidence", body)
		}
		// Oldest first: the photos, then the quote.
		return turn.Answer{Final: `{"summary":"Ask Mara again.","sources":["S2"]}`}
	})
	f.assertJob(judge.id, "done")
	var words string
	if err := db.QueryRow(ctx, "SELECT string_agg(words,'' ORDER BY message) FROM open_requests WHERE verdict<>''").Scan(&words); err != nil || words != "" {
		t.Fatal("kept the owner's words after the verdict", words, err)
	}
	poll()
	if v := idea(); scans != 1 || v.Kind != "awaiting" || v.Title != "No answer yet from Mara Keller" || v.Detail != "Kiln quote" || !strings.Contains(v.Source, "Studio") {
		t.Fatal("suggestion", scans, v)
	}
	// Work mail waits during a vacation.
	exec("UPDATE attention_settings SET areas=areas||'{\"work\":{\"mode\":\"anytime\"}}'")
	exec("INSERT INTO mcp_area_choices(route,principal,area) VALUES($1,'mcp:owner','work')", inbox.ID)
	exec("INSERT INTO day_context(day,owner_mode) VALUES('2030-05-15','vacation')")
	if v := idea(); v.ID != "" {
		t.Fatal("work follow-up during a vacation", v)
	}
	exec("DELETE FROM day_context")
	// An answer found by the regular check ends it before the next scan.
	exec(`UPDATE connector_accounts SET resources=resources||'[{"id":"mail:reply","thread":"t1","state":"mara@example.org · Re: Kiln quote","version":"1"}]'::jsonb WHERE id=$1`, google)
	if v := idea(); v.ID != "" {
		t.Fatal("answered thread or a two day old question", v)
	}
	sent = nil
	now = now.Add(sentInterval)
	exec("UPDATE mcp_polls SET next_check=now()-interval '1 minute',last_success=last_success-interval '1 hour'")
	poll()
	var rows int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM open_requests").Scan(&rows); err != nil || rows != 0 || scans != 2 {
		t.Fatal("kept settled mail", rows, scans, err)
	}
}
