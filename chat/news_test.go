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

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector/daily"
	"waddleby.local/waddleby/turn"
)

// Articles reach the owner only through a news section. A feed creates no
// events, so it can neither interrupt nor start a model by itself.
func TestNewsDatabase(t *testing.T) {
	if os.Getenv("WADDLEBY_TEST_DATABASE") != "disposable" {
		t.Skip("deploy/chat-test.sh")
	}
	ctx, db := disposableChat(t)
	if _, err := db.Exec(ctx, "UPDATE chat_automation SET paused=false,initiative='Balanced'"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	s := NewStore(db, SchedulePolicy{clock: func() time.Time { return now }, zone: time.UTC, connectorChecks: true}, nil)
	feed := turn.ToolAccount{ID: "feeds_0123456789abcdef", Principal: "feeds", Revision: "r1", Name: "Harbour", Service: "feeds", Read: []string{"list_articles"}, Poll: true}
	accounts := []turn.ToolAccount{feed}
	var articles []daily.Article
	for i := range 20 {
		articles = append(articles, daily.Article{ID: fmt.Sprint("a", i), Feed: "Harbour", Title: fmt.Sprintf("Story %02d", i), Link: fmt.Sprintf("https://example.org/%d", i), Published: now.Add(-time.Duration(i) * time.Hour).Format(time.RFC3339)})
	}
	articles = append(articles, daily.Article{ID: "old", Feed: "Harbour", Title: "Last week", Link: "https://example.org/old", Published: now.Add(-6 * 24 * time.Hour).Format(time.RFC3339)})
	s.Gateway = textGateway(func(_ context.Context, _ turn.Scope, q turn.ToolQuery) (string, error) {
		if q.Action == "list_mcp_tools" {
			raw, err := json.Marshal(accounts)
			return string(raw), err
		}
		raw, err := json.Marshal(daily.Result{Source: "Your feeds", Facts: []daily.Fact{}, Articles: articles})
		return string(raw), err
	})
	poll := func() {
		t.Helper()
		if _, err := db.Exec(ctx, "UPDATE mcp_polls SET next_check=now()-interval '1 minute',last_success=last_success-interval '2 hours'"); err != nil {
			t.Fatal(err)
		}
		if err := s.pollOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	poll()
	articles[0].Title = "Story 00 corrected"
	poll()
	var events int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM connector_events").Scan(&events); err != nil || events != 0 {
		t.Fatal("a feed created events", events, err)
	}
	section := func(p BriefPlan, seen []string) (b *MessageBrief, marks []string) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			var err error
			if b, _, err = p.snapshot(ctx, tx, true, now, nil); err == nil {
				marks, _ = b.delta(seen, false)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return b, marks
	}
	plan := BriefPlan{Title: "News", Window: "today", Trigger: "schedule", Sections: []string{"news"}}
	b, marks := section(plan, nil)
	if len(b.Sections) != 1 || len(b.Sections[0].Items) != newsChoice || !strings.HasPrefix(b.Sections[0].Items[0].Text, "Story 00 corrected · Harbour [Open in browser](https://example.org/0)") || strings.Contains(b.text(), "Last week") {
		t.Fatal("wrong choice", b.text())
	}
	b.trimNews()
	if len(b.Sections[0].Items) != newsLimit {
		t.Fatal("untrimmed", len(b.Sections[0].Items))
	}
	if again, _ := section(plan, marks); len(again.Sections) != 0 {
		t.Fatal("repeated articles", again.text())
	}
	mixed := plan
	mixed.Sections = []string{"tasks", "news"}
	if b, _ := section(mixed, nil); len(b.Sections) != 1 || len(b.Sections[0].Items) != newsLimit {
		t.Fatal("too much news in a mixed brief")
	}
	// A focus lets a model choose, from the schedule to the delivered brief.
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	f := investigationFixture{workspaceFixture{t, ctx, s, main}}
	ask := f.send("", "Send me a news brief about ferries every day.")
	s.prepare(ctx, ask)
	ask.proposals = []agenttools.Proposal{{Tool: "manage_brief", Brief: &agenttools.Brief{Action: "create", Title: "News", At: "08:00", Days: []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}, Sections: []string{"news"}, Window: "today", Focus: "ferries"}}}
	f.complete(ask, "Planned.")
	for i, answer := range []string{`{"summary":"Two fit.","sources":["S3","S1"]}`, `{"summary":"","sources":[]}`} {
		if _, err := db.Exec(ctx, "UPDATE brief_plans SET next_at=$1,seen='{}'", now); err != nil {
			t.Fatal(err)
		}
		if err := s.namedBrief(ctx, now); err != nil {
			t.Fatal(err)
		}
		job := f.private("morning")
		f.perform(job, turn.Lark, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
			body := r.History[0].Body
			if !strings.Contains(body, "Select articles.") || !strings.Contains(body, "ferries") || !strings.Contains(body, "Story 05") || strings.Contains(body, "example.org") {
				t.Error("wrong choice for the model", body)
			}
			return turn.Answer{Final: answer}
		})
		now = now.Add(10 * time.Second)
		if err := s.namedBrief(ctx, now); err != nil {
			t.Fatal(err)
		}
		var briefs []string
		if err := db.QueryRow(ctx, "SELECT coalesce(array_agg(m.body ORDER BY m.created_at),'{}') FROM messages m JOIN chat_briefs b ON b.message_id=m.id").Scan(&briefs); err != nil {
			t.Fatal(err)
		}
		if len(briefs) != 1 || !strings.Contains(briefs[0], "Story 00 corrected") || !strings.Contains(briefs[0], "Story 02") || strings.Contains(briefs[0], "Story 01") || strings.Contains(briefs[0], "Two fit") {
			t.Fatal("wrong delivery", i, briefs)
		}
	}
	// Removing the feed removes its articles from the next brief.
	accounts = []turn.ToolAccount{}
	poll()
	if b, _ := section(plan, nil); len(b.Sections) != 0 {
		t.Fatal("news from a removed feed", b.text())
	}
}
