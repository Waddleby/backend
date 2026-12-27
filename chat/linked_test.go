package chat

import (
	"context"
	"encoding/json/v2"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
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
	areas := func(name string, want bool) {
		t.Helper()
		var found bool
		if err := db.QueryRow(ctx, "SELECT areas ? $1 FROM attention_settings", name).Scan(&found); err != nil || found != want {
			t.Fatal("area", name, found, err)
		}
	}
	// A new name becomes an area. A corrected typo leaves none behind.
	change(nil, agenttools.AttentionEdit{Mode: "account", Account: calendar, Area: "voluntering"})
	areas("voluntering", true)
	change(nil, agenttools.AttentionEdit{Mode: "account", Account: calendar, Area: "volunteering"})
	account(calendar, "volunteering", "owner")
	areas("voluntering", false)
	areas("volunteering", true)
	change(nil, agenttools.AttentionEdit{Mode: "auto_account", Account: calendar})
	areas("volunteering", false)
	areas("garden", true)
	change(ErrWorkInvalid, agenttools.AttentionEdit{Mode: "account", Account: calendar, Area: "Not Lower"})
	change(ErrWorkInvalid, agenttools.AttentionEdit{Mode: "account", Account: calendar, Area: "work", Repositories: []agenttools.RepositoryArea{{Name: "lake/ferry", Area: "work"}}})
	change(ErrWorkChanged, agenttools.AttentionEdit{Mode: "account", Account: "linear_0123456789abcdef", Area: "work"})
	change(ErrWorkChanged, agenttools.AttentionEdit{Mode: "account", Account: "slack_ffffffffffffffff", Area: "work"})
	f.do(WorkChange{Action: "set_attention", Rev: 1, Attention: &agenttools.AttentionEdit{Mode: "account", Account: calendar, Area: "work"}}, ErrWorkChanged)

	// Two agreeing corrections. The owner did not decide this one.
	exec("UPDATE attention_settings SET learn=true")
	exec("INSERT INTO notification_areas(connector,account,subject,area) VALUES($1,'mcp:owner','from:a','work'),($1,'mcp:owner','from:b','work')", chat)
	account(chat, "work", "learned")
	change(nil, agenttools.AttentionEdit{Mode: "account", Account: chat})
	account(chat, "", "owner")

	// Repositories differ from their GitHub account.
	const code = "github_0123456789abcdef"
	delivered := func(source, principal, resource, text, want string) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			j := Job{event: true, events: []wakeItem{{connector: source, account: principal, Resource: resource, Text: text}}}
			if err := j.eventLinks(ctx, tx, nil); err != nil {
				return err
			}
			if area := j.events[0].deliveryArea("guess"); area != want {
				t.Fatal(text, "got", area, "want", want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	repositories := []agenttools.RepositoryArea{{Name: "lake/*", Area: "work"}, {Name: "Lake/Ferry", Area: "boats"}, {Name: "lake/notes", Area: ""}}
	change(nil, agenttools.AttentionEdit{Mode: "auto_account", Account: code, Repositories: repositories})
	account(code, "", "none")
	areas("boats", true)
	for text, want := range map[string]string{
		"lake/ferry#7 · Fix": "boats", "lake/ferry-docs#7 · Fix": "work", "Lake/Site · v2": "work", "lake/notes#1 · Fix": "", "hill/ferry#7 · Fix": "guess", "See lake/ferry": "guess",
	} {
		delivered(code, "mcp:old", "notification:1", text, want)
	}
	// Another sign-in starts fresh. A change to the account alone keeps the list.
	delivered(code, "mcp:new", "notification:1", "lake/ferry#7 · Fix", "guess")
	change(nil, agenttools.AttentionEdit{Mode: "account", Account: code})
	delivered(code, "mcp:old", "notification:1", "hill/ferry#7 · Fix", "")
	delivered(code, "mcp:old", "notification:1", "lake/ferry#7 · Fix", "boats")
	for _, a := range view().Accounts {
		if (a.Repositories != nil) != (a.ID == code) || a.ID == code && len(a.Repositories) != 3 {
			t.Fatal("repositories", a)
		}
	}
	change(ErrWorkInvalid, agenttools.AttentionEdit{Mode: "auto_account", Account: code, Repositories: append(repositories, agenttools.RepositoryArea{Name: "LAKE/ferry"})})
	change(nil, agenttools.AttentionEdit{Mode: "auto_account", Account: code, Repositories: []agenttools.RepositoryArea{}})
	areas("boats", false)
	delivered(code, "mcp:old", "notification:1", "lake/ferry#7 · Fix", "guess")
	// An excluded account ignores a guess as well.
	delivered(chat, "mcp:owner", "slack:1", "Lunch", "")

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

	// A repository with other hours keeps a work account on regular checks.
	s.Gateway = textGateway(func(context.Context, turn.Scope, turn.ToolQuery) (string, error) {
		raw, err := json.Marshal([]turn.ToolAccount{{ID: code, Service: "github", Principal: "old", Poll: true, Read: []string{turn.PollTool("github")}}})
		return string(raw), err
	})
	exec(`INSERT INTO mcp_polls(route,connector,principal,last_success,next_check,reason,revision) VALUES($1,$1,'mcp:old',now(),now()+interval '5 minutes','regular','1')`, code)
	for area, work := range map[string]bool{"personal": false, "work": true} {
		change(nil, agenttools.AttentionEdit{Mode: "account", Account: code, Area: "work", Repositories: []agenttools.RepositoryArea{{Name: "lake/ferry", Area: area}}})
		plans, _, err := s.pollPlans(ctx)
		if err != nil || len(plans) != 1 || plans[0].work != work {
			t.Fatal("work checks", area, plans, err)
		}
	}
}
