package inference

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

func TestAttachmentToolBoundary(t *testing.T) {
	const call = `{"id":"r1","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"id","tool":"capture_record","arguments":{"record":{"kind":"Bicycle rental","title":"Riverside","state":"confirmed","quotes":["Riverside bike hire"]}}}}` + "\n"
	for _, x := range []struct {
		name, text string
		count      int
	}{
		{"real", "Riverside bike hire", 1},
		{"unrelated", "River hire", 0},
		{"image only", "", 0},
	} {
		t.Run(x.name, func(t *testing.T) {
			var output bytes.Buffer
			data := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start + call + answer + end
			data = strings.Replace(data, `{"id":4`, `{"id":100,"result":{"data":[]}}
{"id":4`, 1)
			s := session{scope: toolScope{Current: "Main Chat", owner: "Riverside bike hire", Initiative: "Proactive"}, role: turn.Pip, file: &turn.Attachment{Text: x.text}, tools: true, interactive: true, in: io.NopCloser(strings.NewReader(data)), out: &output}
			if _, err := s.play("Read my document."); err != nil || len(s.proposals) != x.count {
				t.Fatal(err, len(s.proposals))
			}
			wire := output.String()
			if !strings.Contains(wire, `"name":"capture_record"`) {
				t.Fatal("missing capture tool")
			}
			for _, forbidden := range []string{"connector_write", "save_memory", "monitor_topic", "replan_topic", "start_worker", "research_topic", "record_costs"} {
				if strings.Contains(wire, `"name":"`+forbidden+`"`) {
					t.Error("file can perform", forbidden)
				}
			}
		})
	}
}

func TestPublicSearchIsolation(t *testing.T) {
	for _, r := range []turn.Role{turn.Pip, turn.Robin, turn.Wren, turn.Kite, turn.Lark, turn.Owl} {
		s := session{role: r, interactive: true, tools: true}
		s.research = true
		if s.skill() != "" {
			t.Fatal("guidance in confined search")
		}
	}
}

func TestMeetingScope(t *testing.T) {
	f := &turn.Attachment{Meeting: true, Name: "Meeting transcript.txt", Text: strings.Repeat("a", turn.MeetingLimit)}
	r := turn.Request{Role: turn.Pip, Interactive: true, History: []turn.Line{{Author: "owner", Body: "Summarize the supplied meeting transcript."}}, File: f}
	sess, err := NewPlanSession(t.Context(), r, Options{}, nil)
	if err != nil || len(sess.Tools) != 0 {
		t.Fatal("meeting scope", err)
	}
	for _, change := range []func(*turn.Request){
		func(q *turn.Request) { q.Tools = true }, func(q *turn.Request) { q.MCP = true },
		func(q *turn.Request) { q.Research = true }, func(q *turn.Request) { q.History = append(q.History, turn.Line{Author: "owner", Body: "private"}) },
		func(q *turn.Request) { q.File.Clipped = true }, func(q *turn.Request) { q.File.JPEG = []byte("unexpected") },
		func(q *turn.Request) { q.File.Meeting = false }, func(q *turn.Request) { q.File.Text += "a" },
	} {
		q := r
		file := *f
		q.File = &file
		change(&q)
		if _, err := NewPlanSession(t.Context(), q, Options{}, nil); err == nil {
			t.Fatal("permitted an unsafe scope")
		}
	}
}
