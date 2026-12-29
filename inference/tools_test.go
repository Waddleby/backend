package inference

import (
	"encoding/json/v2"
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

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

// A running answer takes only text. The tool says so for a message with a file,
// instead of leaving the model to promise something that cannot happen.
func TestFilesCannotJoinRunningWork(t *testing.T) {
	const id = "99999999-0000-4000-8000-000000000001"
	const running = `{"currentTopic":"Main Chat","runningWork":[{"id":"` + id + `","ownerAsked":"Compare the kitchen quotes"}]}`
	const idle = `{"currentTopic":"Main Chat"}`
	photo := &turn.Attachment{Name: "Photo", JPEG: []byte{1}}
	for _, tc := range []struct {
		name, workspace string
		file            *turn.Attachment
		offered, passed bool
	}{
		{"text", running, nil, true, true},
		{"photo", running, photo, true, false},
		{"known document", running, &turn.Attachment{Name: "Quote", Text: "Oak 890", Indexed: true}, true, false},
		{"photo without running work", idle, photo, false, false},
		{"meeting", running, &turn.Attachment{Name: "Meeting", Text: "Notes", Meeting: true}, false, false},
	} {
		s := newSession(turn.Request{Role: turn.Pip, Interactive: true, Tools: true, File: tc.file, Owner: "Use this for the comparison", History: []turn.Line{
			{Author: "workspace", Body: tc.workspace}, {Author: "owner", Body: "Use this for the comparison"}}}, Options{})
		params, err := s.threadParams("Use this for the comparison")
		if err != nil {
			t.Fatal(tc.name, err)
		}
		tools, err := json.Marshal(params["dynamicTools"])
		if err != nil {
			t.Fatal(tc.name, err)
		}
		if got := strings.Contains(string(tools), `"name":"pass_on"`); got != tc.offered || strings.Contains(params["developerInstructions"].(string), runningGuide) != tc.offered {
			t.Errorf("%s: offered %v, and the instructions have to match", tc.name, got)
		}
		if !tc.offered {
			continue
		}
		var out strings.Builder
		s.out = &out
		err = s.play("Use this for the comparison", `{"id":1,"params":{"callId":"pass","tool":"pass_on","arguments":{"target":"`+id+`"}}}`+"\n")
		if refused := strings.Contains(out.String(), "cannot receive a message with a picture or document"); refused == tc.passed || (len(s.proposals) == 1) != tc.passed {
			t.Errorf("%s: %d passed on, %s, %v", tc.name, len(s.proposals), out.String(), err)
		}
	}
}
