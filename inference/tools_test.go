package inference

import (
	"fmt"
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

func TestProposalTools(t *testing.T) {
	const call = `{"id":"tool","params":{"callId":"call-1","tool":"ask_feedback","arguments":{"detail":"Which route?"}}}` + "\n"
	badUpdate := strings.Replace(call, "ask_feedback", "update_topic", 1)
	for _, tc := range []struct {
		name, frames string
		allow        bool
	}{
		{"accepted", call, true},
		{"repeat", call + call, false},
		{"repeat after rejected update", badUpdate + call, false},
		{"unknown", strings.Replace(call, "ask_feedback", "execute", 1), false},
		{"extra", strings.Replace(call, `"detail"`, `"approved":true,"detail"`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output strings.Builder
			s := session{out: &output, tools: true}
			err := s.play("Hello", tc.frames)
			if (err == nil) != tc.allow {
				t.Fatal(err)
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
		return `{"id":"` + id + `","params":{"callId":"` + id + `","tool":"` + tool + `","arguments":{"target":"` + target + `","status":"` + status + `"}}}` + "\n"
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
			input := valid + tc.bad + tc.next
			s := session{scope: scope, out: &out, tools: true}
			err := s.play("Feedback", input)
			if err != nil {
				t.Fatalf("follow-up lost: %v", err)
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

func TestArchiveWithPendingWork(t *testing.T) {
	const id = "aaaaaaaa-1111-1111-1111-111111111111"
	const other = "bbbbbbbb-2222-2222-2222-222222222222"
	call := func(tool, args string) string {
		return `{"id":"` + tool + `","params":{"callId":"` + tool + `","tool":"` + tool + `","arguments":` + args + `}}` + "\n"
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
			input := tc.calls
			scope := toolScope{Current: tc.current, Task: tc.task, Topics: []workTarget{{ID: id}, {ID: other}}}
			s := session{scope: scope, out: &out, tools: true}
			if err := s.play("Archive", input); err != nil || strings.Count(out.String(), `"success":false`) != tc.rejected ||
				len(s.proposals) != strings.Count(tc.calls, "\n")-tc.rejected {
				t.Fatalf("accepted %v, error %v", s.proposals, err)
			}
			if tc.task != "" && tc.current == id && s.proposals[0].Tool != "create_topic" {
				t.Fatal("expected to preserve the task question and reject the archive")
			}
		})
	}
}

func TestDependencyCalls(t *testing.T) {
	const (
		a = "aaaaaaaa-1111-1111-1111-111111111111"
		b = "bbbbbbbb-2222-2222-2222-222222222222"
	)
	history := []turn.Line{{Author: "workspace", Body: `{"currentTopic":"Main Chat","initiative":"Balanced","tasks":[{"id":"` + a + `","main":true},{"id":"` + b + `","plan":{"mode":"prepare","ready":false,"after":["` + a + `"]}}]}`}, {Author: "owner", Body: "Plan this trip"}}
	call := func(key, name, args string) string {
		return `{"id":"` + key + `","params":{"callId":"` + key + `","tool":"` + name + `","arguments":` + args + `}}` + "\n"
	}
	data := call("main", "plan_task", `{"step":"research","target":"`+a+`","after":["`+b+`"],"detail":"Compare flights"}`) +
		call("cycle", "plan_task", `{"step":"manual","target":"`+a+`","after":["`+b+`"]}`) +
		call("busy", "run_task", `{"target":"`+b+`"}`) +
		call("topic", "create_topic", `{"title":"Kyoto","background":"ask","detail":"When?","tasks":["Dates","Flights","Hotels"]}`) +
		call("a", "plan_task", `{"step":"manual","title":"Flights","after":["Dates"]}`) +
		call("b", "plan_task", `{"step":"research","title":"Hotels","after":["Flights"],"detail":"Hotel districts near Kyoto Station"}`) +
		call("cycle2", "plan_task", `{"step":"manual","title":"Dates","after":["Hotels"]}`)
	var out strings.Builder
	s := session{out: &out, tools: true, scope: scopeFor(history)}
	if err := s.play("Plan this trip", data); err != nil || len(s.proposals) != 3 || s.proposals[2].Title != "Hotels" || strings.Count(out.String(), `"success":false`) != 4 {
		t.Fatalf("proposal set %+v, %v", s.proposals, err)
	}
}

func TestProjectToolRouting(t *testing.T) {
	const topic = "aaaaaaaa-1111-1111-1111-111111111111"
	const old = "bbbbbbbb-2222-2222-2222-222222222222"
	scope := toolScope{Current: "Main Chat", Initiative: "Balanced", owner: "Recheck our flights", Topics: []workTarget{{ID: topic}}, ProjectWork: []projectWork{{ID: old, Topic: topic, Kind: "research"}}}
	call := func(key, name, args string) string {
		return `{"id":"` + key + `","params":{"callId":"` + key + `","tool":"` + name + `","arguments":` + args + `}}` + "\n"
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
			input := tt.calls
			var out strings.Builder
			s := session{scope: scope, out: &out, tools: true}
			if err := s.play(scope.owner, input); err != nil {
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

func TestToolsMustBeOffered(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		r := turn.Request{Role: turn.Pip, Interactive: true, Tools: enabled, History: []turn.Line{{Author: "owner", Body: "List schedules"}}}
		s, err := NewPlanSession(t.Context(), r, Options{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Call(Call{Tool: "list_schedules", Args: []byte("{}")}, 1); (err == nil) != enabled {
			t.Fatal("tool scope", enabled, err)
		}
	}
}

// A change exists only behind the gateway. A stale or forged snapshot that
// calls a device writable must not open a second path.
func TestChangesNeedTheGateway(t *testing.T) {
	const workspace = `{"currentTopic":"Main Chat","connectors":[{"id":"homeassistant","operations":["update_light"],"resources":[{"id":"light.desk","state":"off","writable":true}]}]}`
	for _, tool := range []string{"connector_write", "ask_permission"} {
		call := `{"id":"write","params":{"callId":"write","tool":"` + tool + `","arguments":{"integration":"homeassistant","operation":"update_light","destination":"light.desk","detail":"on"}}}` + "\n"
		var out strings.Builder
		s := session{scope: scopeFor([]turn.Line{{Author: "workspace", Body: workspace}}), out: &out, tools: true}
		if err := s.play("Turn on my desk light", call); err == nil || len(s.proposals) != 0 || strings.Contains(out.String(), `"success":true`) {
			t.Fatal(tool, s.proposals, err)
		}
	}
}

func TestDeliveryScope(t *testing.T) {
	const workspace = `{"currentTopic":"Main Chat","connectors":[{"id":"homeassistant","operations":[]}]} `
	sc := scopeFor([]turn.Line{{Author: "workspace", Body: workspace}, {Author: "owner", Body: "Only the important alerts today, the rest on Sunday."}})
	if !sc.allows("set_delivery") {
		t.Fatal("owner can't set a rule for read-only connector")
	}
	const call = `{"id":9,"params":{"callId":"rule","tool":"set_delivery","arguments":{"integration":"homeassistant","destination":"all","status":"important_sunday"}}}`
	input := call + "\n"
	var out strings.Builder
	s := session{scope: sc, out: &out, tools: true}
	if err := s.play("Only the important alerts today, the rest on Sunday.", input); err != nil || len(s.proposals) != 1 || s.proposals[0].Status != "important_sunday" {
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

func TestSetupRouting(t *testing.T) {
	scope := scopeFor([]turn.Line{{Author: "workspace", Body: `{"currentTopic":"Main Chat","purpose":"profile_setup"}`}, {Author: "owner", Body: "Say hello"}})
	if len(scope.specs()) != 0 {
		t.Fatal("introduction must not expose tools")
	}

}

// A note about one moment gets a question. If the model stands by it, the
// note goes through.
func TestMomentaryNoteAsksOnce(t *testing.T) {
	const workspace = `{"currentTopic":"Main Chat"} `
	const owner = "Only the printer invoice from today matters."
	call := func(id string) string {
		return `{"id":"` + id + `","params":{"callId":"` + id + `","tool":"save_memory","arguments":{"section":"delivery","detail":"` + owner + `"}}}` + "\n"
	}
	for _, tries := range []int{1, 2} {
		sc := scopeFor([]turn.Line{{Author: "workspace", Body: workspace}, {Author: "owner", Body: owner}})
		calls := ""
		for i := range tries {
			calls += call(fmt.Sprint("n", i))
		}
		input := calls
		var out strings.Builder
		s := session{scope: sc, out: &out, tools: true}
		if err := s.play(owner, input); err != nil || len(s.proposals) != tries-1 || !strings.Contains(out.String(), "refer to a particular moment") {
			t.Fatal(tries, err, s.proposals)
		}
	}
}
