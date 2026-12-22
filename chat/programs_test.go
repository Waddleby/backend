package chat

import (
	"context"
	"encoding/json/v2"
	"strings"
	"testing"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

func TestProgramDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE chat_automation SET paused=false,initiative='Balanced'"); err != nil {
		t.Fatal(err)
	}
	cfg, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	s := NewStore(db, cfg, nil)
	f := workspaceFixture{t, ctx, s, main}
	reads := 0
	revision := "first"
	s.Gateway = func(_ context.Context, scope turn.Scope, q turn.ToolQuery) (string, error) {
		if !scope.Scheduled {
			t.Fatal("interactive permission")
		}
		if q.Action == "list_mcp_tools" {
			return `[{"account":"studio","service":"linear","name":"Studio","revision":"` + revision + `","read":["list_issues"]}]`, nil
		}
		if !scope.Program || scope.Topic != main || scope.Routes["studio"] != revision || q.Action != "call_mcp_tool" || q.Arguments != `{"limit":1}` || q.Account != "studio" || q.Tool != "list_issues" {
			t.Fatal("scope", q)
		}
		reads++
		return `{"count":7}`, nil
	}
	const body = "```waddleby\n" + `{"commitments":true,"reads":[{"account":"studio","tool":"list_issues","arguments":{"limit":1}}]}
if (!Array.isArray(commitments)) throw Error("missing commitments");
const n = (state.n||0) + Number(input.add||0);
return {alert:state.n===3,state:{n},html:'<style>b{color:red}</style><b>'+ (sources[0].count+n)+'</b><input name="add"><button data-action="add">Add</button>'};` + "\n```"
	job := f.send("", "Make a counter.")
	job.proposals = []agenttools.Proposal{{Tool: "save_document", Title: "My counter", Detail: body}}
	f.complete(job, "Ready.")
	checkPresence(t, f)
	doc := f.snapshot().Documents[0]
	get := func() *ProgramView {
		p, e := s.DocumentAt(ctx, doc.ID, 0)
		if e != nil || p.Document.Program == nil {
			t.Fatal("missing program", e)
		}
		return p.Document.Program
	}
	preview := WorkChange{ChatID: main, Mode: ProtocolMode, Action: "preview_program", Target: doc.ID, Rev: doc.Rev, CommandID: newID(), Answer: "```waddleby\n{}\nreturn {html:preview?bars([[\"<Doc>\",3]]) + routeMap([[\"First\",1,2],[\"Last\",4,6]]):\"no\"}\n```"}
	rawPreview, _ := json.Marshal(preview)
	page, e := s.ChangeWork(ctx, rawPreview)
	if e != nil || !strings.Contains(page.AppPreview, "&lt;Doc&gt;") || !strings.Contains(page.AppPreview, "Last") || reads != 0 {
		t.Fatal("dry run", e, page.AppPreview)
	}
	preview.Answer = "```waddleby\n{\"files\":[\"11111111-1111-4111-8111-111111111111\"]}\nreturn {html:\"empty: \"+files[0].name+files[0].text}\n```"
	rawPreview, _ = json.Marshal(preview)
	page, e = s.ChangeWork(ctx, rawPreview)
	if e != nil || page.AppPreview != "empty: " || reads != 0 {
		t.Fatal("unexpected file access", e)
	}
	preview.ChatID = newID()
	rawPreview, _ = json.Marshal(preview)
	if _, e = s.ChangeWork(ctx, rawPreview); e != ErrChanged {
		t.Fatal("wrong chat preview", e)
	}
	f.do(WorkChange{Action: "app_option", Target: doc.ID, Rev: doc.Rev, Status: "pin"}, nil)
	f.do(WorkChange{Action: "app_option", Target: doc.ID, Rev: doc.Rev, Status: "notify"}, nil)
	if d := f.snapshot().Documents[0]; !d.PinnedApp || !d.AppAlerts {
		t.Fatal("app options lost")
	}
	view := get()
	if !doc.Interactive || len(view.Access) != 2 || view.Digest == "" || view.Status != "idle" || reads != 0 {
		t.Fatal("auto run or missing scope", view)
	}
	run := WorkChange{Action: "run_program", Target: doc.ID, Rev: doc.Rev, CommandID: newID(), Status: "quarter_hour", Digest: view.Digest}
	f.do(run, nil)
	if apps := f.snapshot().Programs; len(apps) != 1 || apps[0].Program.Status != "queued" {
		t.Fatal("missing queued app", apps)
	}
	f.do(run, nil)
	if err := s.runProgram(ctx); err != nil {
		t.Fatal(err)
	}
	view = get()
	if reads != 1 || len(view.History) != 1 || view.Cadence != "quarter_hour" || view.Status != "ready" || view.Next == nil || !strings.Contains(view.HTML, "<b>7</b>") {
		t.Fatal(view, reads)
	}
	click := WorkChange{Action: "run_program", Target: doc.ID, Rev: doc.Rev, RunID: view.ID, Status: "interact", Digest: view.Digest, Title: "add", Answer: `{"add":"3"}`}
	f.do(click, nil)
	if err := s.runProgram(ctx); err != nil {
		t.Fatal(err)
	}
	f.do(click, ErrWorkChanged)
	view = get()
	if reads != 1 || !strings.Contains(view.HTML, "<b>10</b>") {
		t.Fatal("interaction repeated read or lost state", view, reads)
	}
	s.schedule.start, s.schedule.end = 0, 1439
	if _, e := db.Exec(ctx, "UPDATE program_runs SET due_at=now()"); e != nil {
		t.Fatal(e)
	}
	if err := s.runProgram(ctx); err != nil {
		t.Fatal(err)
	}
	s.schedule.start, s.schedule.end = 0, 0
	var early int
	if e := db.QueryRow(ctx, "SELECT count(*) FROM messages WHERE body LIKE 'An alert is ready%'").Scan(&early); e != nil || early != 0 {
		t.Fatal("quiet alert escaped")
	}
	before := s.Gateway
	s.Gateway = func(context.Context, turn.Scope, turn.ToolQuery) (string, error) { return "", context.DeadlineExceeded }
	if _, e := db.Exec(ctx, "UPDATE program_runs SET due_at=now()"); e != nil {
		t.Fatal(e)
	}
	if err := s.runProgram(ctx); err != nil {
		t.Fatal(err)
	}
	s.Gateway = before
	if current := get(); current.Next == nil || current.Reason == "" {
		t.Fatal("transient outage stopped a schedule")
	}
	for range 2 {
		if _, e := db.Exec(ctx, "UPDATE program_runs SET due_at=now()"); e != nil {
			t.Fatal(e)
		}
		if e := s.runProgram(ctx); e != nil {
			t.Fatal(e)
		}
	}
	var alerts int
	if e := db.QueryRow(ctx, "SELECT count(*) FROM messages WHERE body LIKE 'An alert is ready%'").Scan(&alerts); e != nil || alerts != 1 {
		t.Fatal("alert dedup", alerts, e)
	}
	reads -= 3
	view = get()
	run.RunID = view.ID
	run.CommandID = newID()
	f.do(run, nil)
	first, err := s.claimProgram(ctx)
	if err != nil || first == nil {
		t.Fatal("claim", err)
	}
	if _, err = db.Exec(ctx, "UPDATE program_runs SET started_at=now()-interval '2 minutes'"); err != nil {
		t.Fatal(err)
	}
	second, err := s.claimProgram(ctx)
	if err != nil || second == nil || first.lease == second.lease {
		t.Fatal("missing recovery", err)
	}
	if published, err := s.publishProgram(ctx, first, nil, "stale"); err != nil || published || get().Status != "running" {
		t.Fatal("stale result", err)
	}
	f.do(WorkChange{Action: "run_program", Target: doc.ID, Rev: doc.Rev, Status: "stop", RunID: get().ID}, nil)
	if published, err := s.publishProgram(ctx, second, nil, "stale"); err != nil || published || get().Status != "cancelled" {
		t.Fatal("cancel", err)
	}
	run.RunID = get().ID
	run.CommandID = newID()
	f.do(run, nil)
	revision = "different"
	if err = s.runProgram(ctx); err != nil || get().HTML != "" || get().Status != "blocked" || reads != 1 {
		t.Fatal("revoked access", get(), err)
	}
	f.do(WorkChange{Action: "edit_document", Target: doc.ID, Rev: doc.Rev, Title: doc.Title, Answer: strings.Replace(body, "red", "blue", 1)}, nil)
	if v := get(); v.ID != "" || v.Status != "idle" || v.HTML != "" {
		t.Fatal("inherited grant", v)
	}

	// Exercise a fresh edition through the worker, content store and document
	// projection. A second run must recover the private file, not the old grant.
	doc = f.snapshot().Documents[0]
	const pythonBody = "```waddleby\n" + `{"language":"python"}
from pathlib import Path
path = Path("/project/filter")
label = path.read_text() if path.exists() else "first"
path.write_text("saved")
{"html":"<b>"+label+"</b>", "log":[label], "export":{"title":"Board","format":"xlsx","rows":[[label]]}}` + "\n```"
	f.do(WorkChange{Action: "edit_document", Target: doc.ID, Rev: doc.Rev, Title: doc.Title, Answer: pythonBody}, nil)
	doc = f.snapshot().Documents[0]
	for i, label := range []string{"first", "saved"} {
		view = get()
		if view.Language != "python" || len(view.Access) != 0 || view.Digest == "" {
			t.Fatal("invalid python access")
		}
		f.do(WorkChange{Action: "run_program", Target: doc.ID, Rev: doc.Rev, RunID: view.ID, Status: "once", Digest: view.Digest}, nil)
		if err = s.runProgram(ctx); err != nil {
			t.Fatal(err)
		}
		view = get()
		if view.Status != "ready" || len(view.Log) != 1 || view.Log[0] != label || view.HTML != "<b>"+label+"</b>" || view.Download == nil || view.Download.Format != "xlsx" || len(view.Download.Data) < 100 || len(view.History) != i+1 || reads != 1 {
			t.Fatal("missing stored Python result", view.Status, view.Reason, view.Log, len(view.History))
		}
	}
}
