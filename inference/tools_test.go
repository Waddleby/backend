package inference

import (
	"fmt"
	"io"
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

func TestShortenPrivateReview(t *testing.T) {
	call := func(id int, detail string) string {
		return fmt.Sprintf(`{"id":%d,"method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"review-%d","tool":"review_together","arguments":{"detail":%q,"parts":["Route","Budget","Risks"],"at":"5m"}}}`+"\n", id, id, detail)
	}
	const brief = "21 nights in Japan. CHF 10000 for two."
	frames := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start +
		call(8, strings.Repeat("x", 1025)) + call(9, brief) + answer + end
	var out strings.Builder
	s := session{in: io.NopCloser(strings.NewReader(frames)), out: &out, tools: true, scope: toolScope{Current: "trip", Initiative: "Balanced", owner: "Three reviews in five minutes."}}
	if _, err := s.play("Three reviews in five minutes."); err != nil {
		t.Fatal(err)
	}
	if len(s.proposals) != 1 || s.proposals[0].Detail != brief || len(s.proposals[0].Parts) != 3 || s.proposals[0].At != "5m" ||
		strings.Count(out.String(), `"success":false`) != 1 || strings.Count(out.String(), `"success":true`) != 1 {
		t.Fatal("wanted one rejected call and one corrected, timed review group")
	}
}

func TestProposalTools(t *testing.T) {
	const call = `{"id":"tool","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"call-1","tool":"ask_feedback","arguments":{"detail":"Which route?"}}}` + "\n"
	badUpdate := strings.Replace(call, "ask_feedback", "update_topic", 1)
	for _, tc := range []struct {
		name, frames string
		allow        bool
	}{
		{"accepted", call, true},
		{"wrong-thread", strings.Replace(call, `"t"`, `"x"`, 1), false},
		{"wrong-namespace", strings.Replace(call, "waddleby", "external", 1), false},
		{"wrong-turn", strings.Replace(call, `"v"`, `"x"`, 1), false},
		{"repeat", call + call, false},
		{"repeat after rejected update", badUpdate + call, false},
		{"update outside turn", strings.Replace(badUpdate, `"v"`, `"x"`, 1), false},
		{"unknown", strings.Replace(call, "ask_feedback", "execute", 1), false},
		{"extra", strings.Replace(call, `"detail"`, `"approved":true,"detail"`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output strings.Builder
			s := session{in: io.NopCloser(strings.NewReader(strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start + tc.frames + answer + end)), out: &output, tools: true}
			result, err := s.play("Hello")
			if (err == nil) != tc.allow {
				t.Fatal(result, err)
			}
			if tc.allow && (len(s.proposals) != 1 || s.proposals[0].Detail != "Which route?" || !strings.Contains(output.String(), `"dynamicTools"`) || !strings.Contains(output.String(), `"success":true`)) {
				t.Fatal("missing tool result")
			}
		})
	}
}

func TestTopicToolScope(t *testing.T) {
	topic := scopeFor([]turn.Line{{Author: "workspace", Body: `{"currentTopic":"trip","executingTask":"plan"}`}, {Author: "owner", Body: "I like quiet gardens."}})
	for _, spec := range topic.specs() {
		if spec.Name == "save_memory" || spec.Name == "run_task" || strings.Contains(spec.Name, "schedule") {
			t.Fatal("exposed an unavailable tool")
		}
	}
	if !topic.allows("ask_feedback") || topic.allows("save_memory") || !scopeFor(nil).allows("save_memory") {
		t.Fatal("unexpected scope")
	}
}

// A single answer can update the task first, then try to summarize progress
// on its topic. Reject the bad call without losing the rest of this turn.
func TestFollowUpUpdateRecovery(t *testing.T) {
	const topic = "aaaaaaaa-1111-1111-1111-111111111111"
	const task = "bbbbbbbb-2222-2222-2222-222222222222"
	scope := scopeFor([]turn.Line{{Author: "workspace", Body: `{"currentTopic":"` + topic + `","topics":[{"id":"` + topic + `"}],"tasks":[{"id":"` + task + `"}]}`}})
	call := func(id, tool, target, status string) string {
		return `{"id":"` + id + `","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"` + id + `","tool":"` + tool + `","arguments":{"target":"` + target + `","status":"` + status + `"}}}` + "\n"
	}
	valid := call("first", "update_task", task, "Preferences received")
	retry := call("retry", "update_topic", topic, "Quiet gardens")
	for _, tc := range []struct {
		name, bad, next string
	}{
		{"long status", call("bad", "update_topic", topic, strings.Repeat("x", 101)), retry},
		{"invalid UUID", call("bad", "update_topic", "Japan Trip", "Gardens"), retry},
		{"wrong target kind", call("bad", "update_topic", task, "Gardens"), ""},
		{"unlisted task", call("bad", "update_task", "cccccccc-3333-3333-3333-333333333333", "Gardens"), ""},
		{"invalid task status", call("bad", "update_task", task, strings.Repeat("x", 241)), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			input := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start + valid + tc.bad + tc.next + answer + end
			s := session{scope: scope, in: io.NopCloser(strings.NewReader(input)), out: &out, tools: true}
			got, err := s.play("Feedback")
			if err != nil || got != "Hello!" {
				t.Fatalf("follow-up lost: %q, %v", got, err)
			}
			want := 1
			if tc.next != "" {
				want++
			}
			if len(s.proposals) != want || s.proposals[0].Target != task || s.proposals[0].Status != "Preferences received" ||
				(want == 2 && (s.proposals[1].Target != topic || s.proposals[1].Status != "Quiet gardens")) {
				t.Fatalf("unexpected actions: %+v", s.proposals)
			}
			if strings.Count(out.String(), `"success":false`) != 1 || strings.Count(out.String(), `"success":true`) != want {
				t.Fatal("expected one rejection and one success per valid action")
			}
		})
	}
}

func TestScheduleTools(t *testing.T) {
	const id = "aaaaaaaa-1111-1111-1111-111111111111"
	scope := scopeFor([]turn.Line{{Author: "workspace", Body: `{"currentTopic":"Main Chat","schedules":[{"id":"` + id + `","detail":"Pack tickets"}]}`}})
	call := func(key, name, args string) string {
		return `{"id":"` + key + `","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"` + key + `","tool":"` + name + `","arguments":` + args + `}}` + "\n"
	}
	frames := call("list", "list_schedules", "{}") +
		call("early", "schedule_reminder", `{"at":"2020-01-01T00:00:00Z","detail":"Old"}`) +
		call("bad", "schedule_recurring_task", `{"at":"20s","detail":"News","cadence":"hourly"}`) +
		call("new", "schedule_recurring_task", `{"at":"20s","detail":"News","cadence":"daily"}`) +
		call("edit", "update_schedule", `{"at":"30m","target":"`+id+`"}`) +
		call("conflict", "cancel_schedule", `{"target":"`+id+`"}`)
	var output strings.Builder
	input := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start + frames + answer + end
	s := session{scope: scope, in: io.NopCloser(strings.NewReader(input)), out: &output, tools: true}
	if _, err := s.play("Schedules"); err != nil {
		t.Fatal(err)
	}
	if len(s.proposals) != 2 || s.proposals[0].Cadence != "daily" || s.proposals[1].Target != id || !strings.Contains(output.String(), "Pack tickets") || strings.Count(output.String(), `"success":false`) != 3 {
		t.Fatal(s.proposals)
	}
}

func TestTopicPlanning(t *testing.T) {
	call := func(id, name, args string) string {
		return `{"id":"` + id + `","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"` + id + `","tool":"` + name + `","arguments":` + args + `}}` + "\n"
	}
	research := call("plan", "create_topic", `{"title":"Travel","background":"research","detail":"Compare hotels near Kyoto station"}`)
	follow := call("check", "create_topic", `{"title":"Travel","background":"followup","detail":"Review itinerary","at":"24h"}`)
	wait := call("question", "create_topic", `{"title":"Travel","background":"ask","detail":"Which dates?"}`)
	none := call("notes", "create_topic", `{"title":"Travel","background":"none"}`)
	extra := call("extra", "research_topic", `{"detail":"Compare train routes"}`)
	for _, tc := range []struct {
		mode, frames, decision string
		rejections             int
	}{
		{"Quiet", research + wait, "ask", 1},
		{"Balanced", follow + research + extra, "research", 2},
		{"Proactive", follow, "followup", 0},
		{"Proactive", none + extra, "none", 1},
		{"Balanced", wait + call("more", "ask_feedback", `{"detail":"Budget?"}`), "ask", 1},
		{"Balanced", call("missing", "create_topic", `{"title":"Travel"}`) + none, "none", 1},
	} {
		t.Run(tc.mode+"-"+tc.decision, func(t *testing.T) {
			var out strings.Builder
			input := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start + tc.frames + answer + end
			s := session{scope: toolScope{Current: "Main Chat", Initiative: tc.mode}, in: io.NopCloser(strings.NewReader(input)), out: &out, tools: true}
			if _, err := s.play("Plan a trip"); err != nil || len(s.proposals) != 1 || s.proposals[0].Background != tc.decision || strings.Count(out.String(), `"success":false`) != tc.rejections {
				t.Fatalf("decision %v, error %v", s.proposals, err)
			}
		})
	}
}

func TestArchiveWithPendingWork(t *testing.T) {
	const id = "aaaaaaaa-1111-1111-1111-111111111111"
	const other = "bbbbbbbb-2222-2222-2222-222222222222"
	call := func(tool, args string) string {
		return `{"id":"` + tool + `","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"` + tool + `","tool":"` + tool + `","arguments":` + args + `}}` + "\n"
	}
	archive := call("update_topic", `{"target":"`+id+`","state":"archived"}`)
	ask := call("ask_feedback", `{"detail":"Which route?"}`)
	newTopic := call("create_topic", `{"title":"Travel","background":"ask","detail":"Which route?"}`)
	link := call("link_topic", `{"target":"`+id+`"}`)
	for _, tc := range []struct {
		name, current, task, calls string
		rejected                   int
	}{
		{"ask first", id, "", ask + archive, 1},
		{"archive first", id, "", archive + ask, 1},
		{"linked question", "Main Chat", "", link + ask + archive, 1},
		{"other conversation", other, "", archive + ask, 0},
		{"new task", id, "", archive + call("create_task", `{"title":"Compare routes"}`), 1},
		{"targeted reminder", other, "", archive + call("schedule_reminder", `{"target":"`+id+`","at":"5m","detail":"Tickets"}`), 1},
		{"task question first", id, "plan", newTopic + archive, 1},
		{"task archive first", id, "plan", archive + newTopic, 1},
		{"task in another topic", other, "plan", archive + newTopic, 0},
		{"question in new topic", id, "", newTopic + archive, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			input := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start + tc.calls + answer + end
			scope := toolScope{Current: tc.current, Task: tc.task, Topics: []workTarget{{ID: id}, {ID: other}}}
			s := session{scope: scope, in: io.NopCloser(strings.NewReader(input)), out: &out, tools: true}
			if _, err := s.play("Archive"); err != nil || strings.Count(out.String(), `"success":false`) != tc.rejected ||
				len(s.proposals) != strings.Count(tc.calls, "\n")-tc.rejected {
				t.Fatalf("accepted %v, error %v", s.proposals, err)
			}
			if tc.task != "" && tc.current == id && s.proposals[0].Tool != "create_topic" {
				t.Fatal("expected to preserve the task question and reject the archive")
			}
		})
	}
}

func TestForwardTopic(t *testing.T) {
	const id = "aaaaaaaa-1111-1111-1111-111111111111"
	scope := toolScope{Current: "Main Chat", Initiative: "Balanced", Topics: []workTarget{{ID: id}}}
	if !scope.allows("forward_topic") {
		t.Fatal("missing forward tool")
	}
	for _, restricted := range []toolScope{{Current: "Main Chat"}, {Current: id, Topics: scope.Topics}, {Current: "Main Chat", Task: "t", Topics: scope.Topics}} {
		if restricted.allows("forward_topic") {
			t.Fatal("mis-scoped forward tool")
		}
	}
	call := func(key, name, args string) string {
		return `{"id":"` + key + `","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"` + key + `","tool":"` + name + `","arguments":` + args + `}}` + "\n"
	}
	note := `{"target":"` + id + `","detail":"April trip"}`
	input := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start +
		call("wrong", "forward_topic", `{"target":"bbbbbbbb-2222-2222-2222-222222222222","detail":"April"}`) +
		call("good", "forward_topic", note) + call("duplicate", "forward_topic", note) +
		call("research", "research_topic", `{"detail":"Compare routes in April"}`) + answer + end
	var out strings.Builder
	s := session{scope: scope, in: io.NopCloser(strings.NewReader(input)), out: &out, tools: true}
	if _, err := s.play("April works"); err != nil || len(s.proposals) != 2 || s.proposals[0].Tool != "forward_topic" || s.proposals[1].Tool != "research_topic" || strings.Count(out.String(), `"success":false`) != 2 {
		t.Fatalf("unexpected actions %v: %v", s.proposals, err)
	}
}

func TestThreadStartDefersExternalCatalog(t *testing.T) {
	// Ordinary conversation must not wait on an unrelated MCP server.
	input := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start + answer + end
	s := session{
		scope: toolScope{Current: "Main Chat", Initiative: "Proactive", owner: "hello", Topics: []workTarget{{ID: "trip"}}},
		tools: true, in: io.NopCloser(strings.NewReader(input)), out: io.Discard,
		invoke: func(turn.ToolQuery) (string, error) { t.Fatal("unrelated chat opened a server"); return "", nil },
	}
	if _, err := s.play("Hello"); err != nil {
		t.Fatal(err)
	}
}

func TestDependencyCalls(t *testing.T) {
	const (
		a = "aaaaaaaa-1111-1111-1111-111111111111"
		b = "bbbbbbbb-2222-2222-2222-222222222222"
	)
	history := []turn.Line{{Author: "workspace", Body: `{"currentTopic":"Main Chat","initiative":"Balanced","tasks":[{"id":"` + a + `","main":true},{"id":"` + b + `","plan":{"mode":"prepare","ready":false,"after":["` + a + `"]}}]}`}, {Author: "owner", Body: "Plan this trip"}}
	call := func(key, name, args string) string {
		return `{"id":"` + key + `","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"` + key + `","tool":"` + name + `","arguments":` + args + `}}` + "\n"
	}
	data := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start +
		call("main", "plan_task", `{"step":"research","target":"`+a+`","after":["`+b+`"],"detail":"Compare flights"}`) +
		call("cycle", "plan_task", `{"step":"manual","target":"`+a+`","after":["`+b+`"]}`) +
		call("busy", "run_task", `{"target":"`+b+`"}`) +
		call("topic", "create_topic", `{"title":"Kyoto","background":"ask","detail":"When?","tasks":["Dates","Flights","Hotels"]}`) +
		call("a", "plan_task", `{"step":"manual","title":"Flights","after":["Dates"]}`) +
		call("b", "plan_task", `{"step":"research","title":"Hotels","after":["Flights"],"detail":"Hotel districts near Kyoto Station"}`) +
		call("cycle2", "plan_task", `{"step":"manual","title":"Dates","after":["Hotels"]}`) + answer + end
	var out strings.Builder
	s := session{in: io.NopCloser(strings.NewReader(data)), out: &out, tools: true, scope: scopeFor(history)}
	if _, err := s.play("Plan this trip"); err != nil || len(s.proposals) != 3 || s.proposals[2].Title != "Hotels" || strings.Count(out.String(), `"success":false`) != 4 {
		t.Fatalf("proposal set %+v, %v", s.proposals, err)
	}
}

func TestProjectToolRouting(t *testing.T) {
	const topic = "aaaaaaaa-1111-1111-1111-111111111111"
	const old = "bbbbbbbb-2222-2222-2222-222222222222"
	scope := toolScope{Current: "Main Chat", Initiative: "Balanced", owner: "Recheck our flights", Topics: []workTarget{{ID: topic}}, ProjectWork: []projectWork{{ID: old, Topic: topic, Kind: "research"}}}
	call := func(key, name, args string) string {
		return `{"id":"` + key + `","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"` + key + `","tool":"` + name + `","arguments":` + args + `}}` + "\n"
	}
	replan := call("change", "replan_topic", `{"target":"`+topic+`","title":"Departure","detail":"April 12","adjustments":[{"id":"`+old+`","brief":"Direct flights to Tokyo April 12"}]}`)
	another := call("search", "research_topic", `{"target":"`+topic+`","detail":"Tokyo flights for April 12 including baggage"}`)
	watch := call("watch", "monitor_topic", `{"title":"Direct flights","detail":"Nonstop Zurich to Tokyo on April 12","compare":"below","threshold":"900","unit":"CHF"}`)
	for _, tt := range []struct {
		name, calls, accepted string
		rejected              int
	}{
		{"replan first", replan + another, "replan_topic", 1},
		{"search first", another + replan, "research_topic", 1},
		{"separate searches", another + call("rail", "research_topic", `{"target":"`+topic+`","detail":"Regional rail passes"}`), "research_topic", 0},
		{"duplicate brief", another + strings.ReplaceAll(another, `"search"`, `"copy"`), "research_topic", 1},
		{"monitor linked project", replan + watch, "monitor_topic", 0},
		{"unscoped monitor", watch, "", 1},
		{"unknown work", strings.Replace(replan, old, topic, 1), "", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			input := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start + tt.calls + answer + end
			var out strings.Builder
			s := session{scope: scope, in: io.NopCloser(strings.NewReader(input)), out: &out, tools: true}
			if _, err := s.play(scope.owner); err != nil {
				t.Fatal(err)
			}
			if strings.Count(out.String(), `"success":false`) != tt.rejected || len(s.proposals) != strings.Count(tt.calls, "\n")-tt.rejected {
				t.Fatalf("unexpected proposals %+v", s.proposals)
			}
			if n := len(s.proposals); n > 0 && (s.proposals[n-1].Target != topic || s.proposals[n-1].Tool != tt.accepted) {
				t.Fatal(s.proposals)
			}
		})
	}
}

func TestResearchKeepsAcceptedTopic(t *testing.T) {
	const a = "aaaaaaaa-1111-1111-1111-111111111111"
	const b = "bbbbbbbb-2222-2222-2222-222222222222"
	scope := toolScope{Current: "Main Chat", Initiative: "Balanced", Topics: []workTarget{{ID: a}, {ID: b}}}
	call := func(key, name, args string) string {
		return `{"id":"` + key + `","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"` + key + `","tool":"` + name + `","arguments":` + args + `}}` + "\n"
	}
	input := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start +
		call("first", "link_topic", `{"target":"`+a+`"}`) +
		call("research", "research_topic", `{"detail":"Compare train routes"}`) +
		call("second", "link_topic", `{"target":"`+b+`"}`) + answer + end
	var out strings.Builder
	s := session{scope: scope, in: io.NopCloser(strings.NewReader(input)), out: &out, tools: true}
	if _, err := s.play("Compare routes and link both trips"); err != nil || len(s.proposals) != 3 || s.proposals[1].Target != a {
		t.Fatalf("research destination changed: %+v, %v", s.proposals, err)
	}
}

func toolLifecycle(id, call string) string {
	item := `,"params":{"threadId":"t","turnId":"v","item":{"type":"dynamicToolCall","id":"` + id + `"}}}` + "\n"
	return `{"method":"item/started"` + item + call + `{"method":"item/completed"` + item
}

func TestDynamicToolLifecycle(t *testing.T) {
	const read = `{"id":"tool","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"read","tool":"list_schedules","arguments":{}}}` + "\n"
	for _, enabled := range []bool{true, false} {
		var out strings.Builder
		prefix := prelude
		if enabled {
			prefix = strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1)
		}
		s := session{tools: enabled, in: io.NopCloser(strings.NewReader(prefix + start + toolLifecycle("read", read) + answer + end)), out: &out}
		result, err := s.play("List schedules")
		if enabled && (err != nil || result != "Hello!" || len(s.proposals) != 0 || !strings.Contains(out.String(), `"success":true`)) {
			t.Fatal(result, err)
		}
		if !enabled && err == nil {
			t.Fatal("accepted a tool while disabled")
		}
	}
}

func TestLinkedQuestionRouting(t *testing.T) {
	const id = "aaaaaaaa-1111-1111-1111-111111111111"
	call := func(tool, args string) string {
		return `{"id":"` + tool + `","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"` + tool + `","tool":"` + tool + `","arguments":` + args + `}}` + "\n"
	}
	link := call("link_topic", `{"target":"`+id+`"}`)
	for _, question := range []string{
		call("ask_feedback", `{"detail":"Which route?"}`),
		call("ask_permission", `{"integration":"Slack","destination":"#travel","detail":"Post the itinerary?"}`),
	} {
		for _, task := range []string{"", "plan"} {
			var out strings.Builder
			scope := toolScope{Current: "Main Chat", Task: task, Topics: []workTarget{{ID: id}}}
			input := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start + link + question + answer + end
			s := session{scope: scope, tools: true, out: &out, in: io.NopCloser(strings.NewReader(input))}
			if _, err := s.play("Plan"); err != nil || len(s.proposals) != 2 {
				t.Fatalf("expected link and question: %v, %v", s.proposals, err)
			}
			_, result, ok := strings.Cut(out.String(), "Question recorded.")
			if !ok || strings.Contains(result, "inside that topic") != (task == "") || strings.Contains(result, "stays with the task") != (task != "") {
				t.Errorf("task %q, %s: wrong route in %s", task, s.proposals[1].Tool, result)
			}
		}
	}
}

// A device action exists only behind the gateway. A stale or forged snapshot
// that calls a device writable must not reopen a second path.
func TestDeviceActionsNeedTheGateway(t *testing.T) {
	const workspace = `{"currentTopic":"Main Chat","connectors":[{"id":"homeassistant","operations":["update_light"],"resources":[{"id":"light.desk","state":"off","writable":true}]}]}`
	const call = `{"id":"write","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"write","tool":"connector_write","arguments":{"integration":"homeassistant","operation":"update_light","destination":"light.desk","detail":"on"}}}` + "\n"
	input := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start + call + answer + end
	var out strings.Builder
	s := session{scope: scopeFor([]turn.Line{{Author: "workspace", Body: workspace}}), in: io.NopCloser(strings.NewReader(input)), out: &out, tools: true}
	if _, err := s.play("Turn on my desk light"); err != nil || len(s.proposals) != 0 || strings.Count(out.String(), `"success":false`) != 1 {
		t.Fatal(s.proposals, err)
	}
}

func TestHomeSearchLimitKeepsReply(t *testing.T) {
	var calls, output strings.Builder
	for i := range 14 {
		fmt.Fprintf(&calls, `{"id":"%[1]d","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"call-%[1]d","tool":"search_home","arguments":{"query":"","offset":%[2]d}}}`+"\n", i, i*20)
	}
	input := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start + calls.String() + answer + end
	reads := 0
	s := session{tools: true, in: io.NopCloser(strings.NewReader(input)), out: &output, home: func(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
		reads++
		return turn.SnapshotPage{Total: 1494, Next: q.Offset + 20}, nil
	}}
	got, err := s.play("How is my home?")
	if err != nil || got != "Hello!" || reads != 12 || strings.Count(output.String(), `"success":false`) != 2 {
		t.Fatal(got, reads, err)
	}
}

func TestDeliveryScope(t *testing.T) {
	const workspace = `{"currentTopic":"Main Chat","connectors":[{"id":"homeassistant","operations":[]}]} `
	sc := scopeFor([]turn.Line{{Author: "workspace", Body: workspace}, {Author: "owner", Body: "Only the important alerts today, the rest on Sunday."}})
	if !sc.allows("set_delivery") {
		t.Fatal("owner can't set a rule for read-only connector")
	}
	const call = `{"id":9,"method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"rule","tool":"set_delivery","arguments":{"integration":"homeassistant","destination":"all","status":"important_sunday"}}}`
	input := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start + call + "\n" + answer + end
	var out strings.Builder
	s := session{scope: sc, in: io.NopCloser(strings.NewReader(input)), out: &out, tools: true}
	if _, err := s.play("Only the important alerts today, the rest on Sunday."); err != nil || len(s.proposals) != 1 || s.proposals[0].Status != "important_sunday" {
		t.Fatal("missing rule", err, s.proposals)
	}
	sc.Task = "automated"
	if sc.allows("set_delivery") {
		t.Fatal("background task could change rules")
	}
	sc.Task = ""
	sc.Current = "other"
	if sc.allows("set_delivery") {
		t.Fatal("topic could change rules")
	}
}

func TestWorkspaceSearch(t *testing.T) {
	const lookup = `{"id":"lookup","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"lookup","tool":"search_workspace","arguments":{"query":"studio","offset":0}}}` + "\n"
	input := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start + lookup + answer + end
	var out strings.Builder
	s := session{in: io.NopCloser(strings.NewReader(input)), out: &out, tools: true}
	s.google = func(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
		if q.Source != "google" || q.Query != "studio" {
			t.Fatal(q)
		}
		return turn.SnapshotPage{Entities: []turn.SnapshotItem{{ID: "calendar:one", State: "Studio booking"}}, Total: 1}, nil
	}
	if _, err := s.play("Find my studio booking"); err != nil || s.metrics.Reads != 1 || !strings.Contains(out.String(), "Studio booking") || len(s.proposals) > 0 {
		t.Fatalf("workspace search failed, reads=%d, err=%v", s.metrics.Reads, err)
	}
}

func TestMixedPreferenceAndResearch(t *testing.T) {
	const topic = "aaaaaaaa-1111-1111-1111-111111111111"
	const preference = "I prefer departure times that let me take the train."
	const owner = "The fare is fine. " + preference
	input := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start +
		`{"id":"a","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"a","tool":"save_memory","arguments":{"detail":"` + preference + `","scope":"global","section":"travel"}}}` + "\n" +
		`{"id":"b","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"b","tool":"research_topic","arguments":{"detail":"Compare airport train timetables"}}}` + "\n" + answer + end
	var out strings.Builder
	s := session{in: io.NopCloser(strings.NewReader(input)), out: &out, tools: true, scope: toolScope{Current: topic, owner: owner, Initiative: "Balanced"}}
	if _, err := s.play(owner); err != nil {
		t.Fatal(err)
	}
	if len(s.proposals) != 2 || s.proposals[0].Section != "core" || s.proposals[0].Detail != preference || s.proposals[1].Tool != "research_topic" || !strings.Contains(out.String(), "owner review") {
		t.Fatalf("unexpected proposals: %+v", s.proposals)
	}
}

func TestSetupRouting(t *testing.T) {
	scope := scopeFor([]turn.Line{{Author: "workspace", Body: `{"currentTopic":"Main Chat","purpose":"profile_setup"}`}, {Author: "owner", Body: "Say hello"}})
	if len(scope.specs()) != 0 {
		t.Fatal("introduction must not expose tools")
	}

}

func TestDreamHintScope(t *testing.T) {
	topic := toolScope{Current: "project", Learning: true, owner: "The morning ferry worked."}
	if !topic.allows("hint_dreamer") {
		t.Fatal("topic cannot suggest a review")
	}
	for _, scope := range []toolScope{{Current: "Main Chat", Learning: true, owner: "Hello"}, {Current: "project", owner: "Hello"}, {Current: "project", Learning: true, Task: "t", owner: "Hello"}} {
		if scope.allows("hint_dreamer") {
			t.Fatal("unexpected hint grant")
		}
	}
}

// A note about one moment gets a question. If the model stands by it, the
// note goes through.
func TestMomentaryNoteAsksOnce(t *testing.T) {
	const workspace = `{"currentTopic":"Main Chat"} `
	const owner = "Only the printer invoice from today matters."
	call := func(id string) string {
		return `{"id":"` + id + `","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"` + id + `","tool":"save_memory","arguments":{"section":"delivery","detail":"` + owner + `"}}}` + "\n"
	}
	for _, tries := range []int{1, 2} {
		sc := scopeFor([]turn.Line{{Author: "workspace", Body: workspace}, {Author: "owner", Body: owner}})
		calls := ""
		for i := range tries {
			calls += call(fmt.Sprint("n", i))
		}
		input := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start + calls + answer + end
		var out strings.Builder
		s := session{scope: sc, in: io.NopCloser(strings.NewReader(input)), out: &out, tools: true}
		if _, err := s.play(owner); err != nil || len(s.proposals) != tries-1 || !strings.Contains(out.String(), "refer to a particular moment") {
			t.Fatal(tries, err, s.proposals)
		}
	}
}
