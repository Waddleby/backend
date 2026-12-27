package chat

import (
	"context"
	"encoding/json/v2"
	"fmt"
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
	sent := []turn.OpenRequest{{Thread: "t1", Message: "m1", To: "Mara Keller", Subject: "Kiln quote", Words: "Could you send the quote?", Sent: now.AddDate(0, 0, -5)}, {Thread: "t3", Message: "m3", To: "Noa", Subject: "Photos", Words: "Aren't they lovely?", Sent: now.AddDate(0, 0, -6)}, {Thread: "t2", Message: "m2", To: "Sam", Subject: "Door code", Words: "Which door?", Sent: now.AddDate(0, 0, -2)}}
	scans, mail := 0, `[]`
	s.Gateway = textGateway(func(_ context.Context, scope turn.Scope, q turn.ToolQuery) (string, error) {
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
	})
	poll := func() {
		t.Helper()
		if err := s.pollOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	ideas := func() (found []Opportunity) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			var main string
			err := tx.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main)
			if err == nil {
				found, err = awaitedReplies(ctx, tx, now, main)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return found
	}
	idea := func() Opportunity {
		t.Helper()
		if all := ideas(); len(all) > 0 {
			return all[0]
		}
		return Opportunity{}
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

	// Slack reports only where something was asked. The place is read again
	// once an answer is late. A pull request needs no judgement.
	slack := turn.ToolAccount{ID: "slack_0123456789abcdef", Principal: "team", Revision: "r2", Name: "Crew", Service: "slack", Read: []string{"slack_read_channel", "slack_read_thread"}}
	github := turn.ToolAccount{ID: "github_0123456789abcdef", Principal: "code", Revision: "r3", Name: "Code", Service: "github", Read: []string{"list_notifications", "search_pull_requests", "issue_read"}, Poll: true}
	accounts := []turn.ToolAccount{slack, github}
	early, late := turn.RequestLead{Channel: "D1", Message: fmt.Sprintf("%d.000100", now.Add(-time.Hour).Unix())}, turn.RequestLead{Channel: "C1", Message: fmt.Sprintf("%d.000200", now.AddDate(0, 0, -6).Unix()), Thread: "1.2"}
	for _, lead := range []turn.RequestLead{early, late, late} {
		if err := s.NoteRequest(ctx, "mcp:team", lead); err != nil {
			t.Fatal(err)
		}
	}
	var asked []turn.RequestLead
	s.Gateway = textGateway(func(_ context.Context, _ turn.Scope, q turn.ToolQuery) (string, error) {
		var rows []turn.OpenRequest
		switch {
		case q.Action == "list_mcp_tools":
			raw, err := json.Marshal(accounts)
			return string(raw), err
		case q.Action != turn.SentPoll:
			return "[]", nil
		case q.Account == slack.ID:
			if q.Tool != "slack_read_channel" || json.Unmarshal([]byte(q.Arguments), &asked) != nil {
				t.Error("wrong scan", q)
			}
			rows = []turn.OpenRequest{{Thread: "C1:1.2", Message: "C1:" + late.Message, To: "Ivo", Subject: "#kiln", Words: "Can you unlock the store?", Link: "https://crew.slack.com/x", Sent: now.AddDate(0, 0, -6)}}
		case q.Account == github.ID:
			rows = []turn.OpenRequest{{Thread: "crew/site#4", Message: "crew/site#4@1", To: "@noa", Subject: "crew/site#4 · Fix the map", Link: "https://github.com/crew/site/pull/4", Sent: now.AddDate(0, 0, -7), Review: true}}
		}
		raw, err := json.Marshal(rows)
		return string(raw), err
	})
	poll()
	if len(asked) != 1 || asked[0] != late {
		t.Fatal("wrong places", asked)
	}
	if all := ideas(); len(all) != 1 || all[0].Title != "Still waiting for a review from @noa" || !strings.Contains(all[0].Basis, "/pull/4") || all[0].Source != "GitHub" && !strings.HasPrefix(all[0].Source, "GitHub · ") {
		t.Fatal("review reminder", all)
	}
	judge = f.private("morning")
	f.perform(judge, turn.Lark, func(turn.Request, <-chan turn.Update) turn.Answer {
		return turn.Answer{Final: `{"summary":"","sources":["S1"]}`}
	})
	if all := ideas(); len(all) != 2 || all[1].Title != "No answer yet from Ivo" || all[1].Detail != "#kiln" {
		t.Fatal("chat reminder", all)
	}
	// Losing one of the permissions forgets that account at once.
	accounts[0].Read = []string{"slack_read_channel"}
	poll()
	if err := db.QueryRow(ctx, "SELECT (SELECT count(*) FROM request_leads)+(SELECT count(*) FROM open_requests WHERE route LIKE 'slack%')").Scan(&rows); err != nil || rows != 0 || len(ideas()) != 1 {
		t.Fatal("kept requests without permission", rows, err)
	}
}
