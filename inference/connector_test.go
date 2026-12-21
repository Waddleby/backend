package inference

import (
	"io"
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

func TestConnectorConsent(t *testing.T) {
	scope := scopeFor([]turn.Line{{Author: "workspace", Body: `{"currentTopic":"Main Chat","connectors":[{"id":"demo","operations":["update_message"]}]}`}, {Author: "owner", Body: "Update it"}})
	if (toolScope{}).allows("connector_write") || !scope.allows("connector_write") {
		t.Fatal("connector unavailable or leaked")
	}
	const call = `{"id":"tool","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"call-1","tool":"connector_write","arguments":{"integration":"demo","operation":"update_message","destination":"message/1","detail":"New body"}}}` + "\n"
	for _, tc := range []struct {
		input string
		count int
	}{
		{call, 1}, {strings.Replace(call, "update_message", "delete_message", 1), 0},
		{strings.Replace(call, `"detail"`, `"approved":true,"detail"`, 1), 0},
	} {
		var output strings.Builder
		s := session{in: io.NopCloser(strings.NewReader(strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start + tc.input + answer + end)), out: &output, scope: scope, tools: true}
		if _, err := s.play("Update it"); err != nil || len(s.proposals) != tc.count ||
			strings.Count(output.String(), `"success":true`) != tc.count || strings.Count(output.String(), `"success":false`) != 1-tc.count {
			t.Fatal("wrong write proposal or tool response", err, s.proposals)
		}
		if tc.count == 1 {
			p := s.proposals[0]
			if p.Tool != "connector_write" || p.Integration != "demo" || p.Operation != "update_message" || p.Destination != "message/1" || p.Detail != "New body" {
				t.Fatal("changed the requested action")
			}
		}
	}
}
