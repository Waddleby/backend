package chat

import (
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
)

func TestLinkedDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	now := time.Date(2030, 5, 10, 10, 0, 0, 0, time.UTC)
	cfg, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	cfg.clock = func() time.Time { return now }
	s := NewStore(db, cfg, nil)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	f := workspaceFixture{t, ctx, s, main}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const calendar, mail, chat = "google_0123456789abcdef.calendar", "google_0123456789abcdef.gmail", "slack_0123456789abcdef"
	for _, route := range []string{calendar, mail, chat, "weather_0123456789abcdef"} {
		exec(`INSERT INTO mcp_polls(route,connector,principal,last_success,next_check,reason,revision) VALUES($1,split_part($1,'.',1),'mcp:owner',now(),now()+interval '5 minutes','regular','1')`, route)
	}
	exec(`INSERT INTO connector_accounts(id,account,operations,read_at,resources)
        VALUES('google_0123456789abcdef','mcp:owner','{}',now(),'[{"id":"calendar:away","version":"1","state":"2030-05-10 – 2030-05-11 busy · My annual leave"}]')`)
	// A choice for a disconnected account stays listed. Two identities for one
	// route leave no safe target.
	exec("INSERT INTO mcp_area_choices(route,principal,area) VALUES('github_0123456789abcdef','mcp:old','work'),('linear_0123456789abcdef','mcp:a','work'),('linear_0123456789abcdef','mcp:b','personal')")
	exec(`UPDATE attention_settings SET areas=areas||'{"garden":{"mode":"anytime"}}'`)

	view := func() *Linked {
		t.Helper()
		v, err := s.Linked(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	account := func(id, area, origin string) {
		t.Helper()
		for _, a := range view().Accounts {
			if a.ID == id {
				if a.Area != area || a.Origin != origin {
					t.Fatal("got", a, "want", area, origin)
				}
				return
			}
		}
		if origin != "" {
			t.Fatal("missing account", id)
		}
	}
	day := func(mode, origin, detail string) {
		t.Helper()
		if d := view().Day; d != (LinkedDay{mode, origin, detail}) {
			t.Fatal("got", d, "want", mode, origin, detail)
		}
	}
	change := func(want error, c agenttools.AttentionEdit) {
		t.Helper()
		var rev int64
		if err := db.QueryRow(ctx, "SELECT rev FROM attention_settings").Scan(&rev); err != nil {
			t.Fatal(err)
		}
		f.do(WorkChange{Action: "set_attention", Rev: rev, Attention: &c}, want)
	}

	account(calendar, "", "none")
	account("github_0123456789abcdef", "work", "owner")
	account("linear_0123456789abcdef", "", "")
	account("weather_0123456789abcdef", "", "")
	change(nil, agenttools.AttentionEdit{Mode: "account", Account: calendar, Area: "work"})
	account(calendar, "work", "owner")
	account(mail, "", "none")
	change(nil, agenttools.AttentionEdit{Mode: "account", Account: mail, Area: "garden"})
	account(mail, "garden", "owner")
	change(nil, agenttools.AttentionEdit{Mode: "account", Account: calendar})
	account(calendar, "", "owner")
	change(nil, agenttools.AttentionEdit{Mode: "auto_account", Account: calendar})
	account(calendar, "", "none")
	change(ErrWorkInvalid, agenttools.AttentionEdit{Mode: "account", Account: calendar, Area: "unknown"})
	change(ErrWorkChanged, agenttools.AttentionEdit{Mode: "account", Account: "linear_0123456789abcdef", Area: "work"})
	change(ErrWorkChanged, agenttools.AttentionEdit{Mode: "account", Account: "slack_ffffffffffffffff", Area: "work"})
	f.do(WorkChange{Action: "set_attention", Rev: 1, Attention: &agenttools.AttentionEdit{Mode: "account", Account: calendar, Area: "work"}}, ErrWorkChanged)

	// Two agreeing corrections. The owner did not decide this one.
	exec("UPDATE attention_settings SET learn=true")
	exec("INSERT INTO notification_areas(connector,account,subject,area) VALUES($1,'mcp:owner','from:a','work'),($1,'mcp:owner','from:b','work')", chat)
	account(chat, "work", "learned")
	change(nil, agenttools.AttentionEdit{Mode: "account", Account: chat})
	account(chat, "", "owner")

	day("ordinary", "hours", "")
	exec("INSERT INTO day_context(day,inferred) VALUES('2030-05-09','vacation')")
	exec("UPDATE attention_settings SET starts='09:30'")
	day("vacation", "previous", "")
	exec("INSERT INTO day_context(day,inferred,evidence,valid_until,support) VALUES('2030-05-10','vacation','day',now()+interval '6 minutes',$1)",
		daySupport(briefSource{Kind: "all_day", Label: "All day My annual leave"}))
	day("vacation", "calendar", "My annual leave")
	change(nil, agenttools.AttentionEdit{Mode: "today", Area: "work"})
	day("work", "owner", "")
	change(nil, agenttools.AttentionEdit{Mode: "today", Area: "auto"})
	day("vacation", "calendar", "My annual leave")
	// A paired device reads the same overview.
	if page, err := s.Apps(ctx); err != nil || page.Linked == nil || page.Linked.Day != view().Day || len(page.Linked.Accounts) != len(view().Accounts) {
		t.Fatal("missing overview for devices", err)
	}
}
