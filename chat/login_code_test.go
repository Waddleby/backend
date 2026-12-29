package chat

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/push"
	"waddleby.local/waddleby/telemetry"
	"waddleby.local/waddleby/turn"
)

// Reading one of these codes is enough to take over an account. Follow it from
// the mail check to the owner's screen, and nowhere else.
func TestLoginCodeDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE chat_automation SET paused=false,initiative='Balanced'")
	now := time.Now().UTC().Truncate(time.Second)
	s := NewStore(db, SchedulePolicy{clock: func() time.Time { return now }, zone: time.UTC, connectorChecks: true}, nil)
	s.Metrics = telemetry.New("worker", io.Discard)
	if err := s.ConfigureTriage(TriageConfig{Mode: "local", Window: 2 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	mail := turn.ToolAccount{ID: "google_0123456789abcdef.gmail", Principal: "owner", Revision: "r1", Name: "Personal", Service: "gmail", Read: []string{"search_threads"}, Poll: true}
	messages, history := `[]`, 100
	s.Gateway = textGateway(func(_ context.Context, _ turn.Scope, q turn.ToolQuery) (string, error) {
		if q.Action == "list_mcp_tools" {
			raw, err := json.Marshal([]turn.ToolAccount{mail})
			return string(raw), err
		}
		return fmt.Sprintf(`{"cursor":{"historyId":"%d"},"messages":%s}`, history, messages), nil
	})
	poll := func() {
		t.Helper()
		if err := s.pollOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	poll()
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	f := workspaceFixture{t, ctx, s, main}
	choose := func(mode string, want error) {
		t.Helper()
		var rev int64
		if err := db.QueryRow(ctx, "SELECT rev FROM attention_settings").Scan(&rev); err != nil {
			t.Fatal(err)
		}
		f.do(WorkChange{Action: "login_codes", Rev: rev, Status: mode}, want)
	}
	receive := func(id string) {
		t.Helper()
		now = now.Add(6 * time.Minute)
		history++
		messages = fmt.Sprintf(`[{"id":%q,"thread":%q,"from":"no-reply@example.org","subject":"Your login code","code":"482913"}]`, id, id)
		poll()
	}
	shown := func() []Message {
		t.Helper()
		page, err := s.History(ctx, Window{Limit: 50, Cursor: 1 << 60})
		if err != nil {
			t.Fatal(err)
		}
		var found []Message
		for _, m := range page.Messages {
			if m.LoginCode != nil {
				found = append(found, m)
			}
		}
		return found
	}
	// A code from a gateway that has not seen the change yet is dropped.
	receive("28c2f0a9b7d3e410")
	if len(shown()) != 0 {
		t.Fatal("hidden code shown")
	}
	exec("UPDATE connector_events SET state='silent' WHERE resource_id='mail:28c2f0a9b7d3e410'")
	choose("forward", ErrWorkInvalid)
	choose("notify", nil)
	if mode, err := s.LoginCodes(ctx); err != nil || mode != "notify" {
		t.Fatal(mode, err)
	}
	exec(`INSERT INTO push_devices(id,token,quiet,zone) VALUES('5d5b1f0e-3c57-4c0e-9d7c-0f6d1c1b7a10',repeat('ab',32),true,'UTC')`)
	defer exec("DELETE FROM push_devices")
	now = time.Date(now.Year(), now.Month(), now.Day()+1, 3, 0, 0, 0, time.UTC)
	receive("28c2f0a9b7d3e411")
	got := shown()
	if len(got) != 1 || got[0].LoginCode.Code != "482913" || !strings.Contains(got[0].Body, "no-reply@example.org") || !strings.Contains(got[0].Body, "mail.google.com") {
		t.Fatal("code not shown", got)
	}
	var how string
	if err := db.QueryRow(ctx, "SELECT state||'/'||reason FROM connector_events WHERE message_id=$1", got[0].ID).Scan(&how); err != nil || how != "delivered/login_code" {
		t.Fatal(how, err)
	}
	var leaked int
	if err := db.QueryRow(ctx, `SELECT (SELECT count(*) FROM messages WHERE body LIKE '%482913%')+(SELECT count(*) FROM connector_events e WHERE e::text LIKE '%482913%')
 +(SELECT count(*) FROM connector_accounts a WHERE a::text LIKE '%482913%')+(SELECT count(*) FROM mcp_polls p WHERE p::text LIKE '%482913%')`).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatal("code stored elsewhere", leaked, err)
	}
	// Reading the same mail again sends nothing new.
	history++
	poll()
	if len(shown()) != 1 {
		t.Fatal("repeated")
	}
	var alerts []push.Alert
	if err := s.deliverOne(ctx, func(_ context.Context, a push.Alert) push.Outcome { alerts = append(alerts, a); return push.Sent }); err != nil || len(alerts) != 1 || alerts[0].Kind != "code" || alerts[0].MessageID != got[0].ID {
		t.Fatal("push at night", alerts, err)
	}
	receive("28c2f0a9b7d3e412")
	exec("DELETE FROM login_codes")
	exec("INSERT INTO login_codes(message_id,code,expires_at) SELECT message_id,'482913',now() FROM connector_events WHERE reason='login_code'")
	if len(shown()) != 0 {
		t.Fatal("expired code shown")
	}
	if err := s.expireCodes(ctx); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := db.QueryRow(ctx, "SELECT (SELECT count(*) FROM login_codes)+(SELECT count(*) FROM chat_push)").Scan(&left); err != nil || left != 0 {
		t.Fatal("expired code or alert kept", left, err)
	}
	receive("28c2f0a9b7d3e413")
	choose("hide", nil)
	if len(shown()) != 0 {
		t.Fatal("code kept after hiding")
	}
}
