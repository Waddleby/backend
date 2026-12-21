package inference

import (
	"slices"
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

type writeFunc func([]byte) (int, error)

func (f writeFunc) Write(p []byte) (int, error) { return f(p) }

func TestAcknowledgedInputs(t *testing.T) {
	for _, tc := range []struct {
		name, tail string
		want       []int64
	}{
		{"different turn", `{"id":7,"result":{"turnId":"another"}}` + "\n" + answer + end, []int64{11}},
		{"acknowledged", `{"id":7,"result":{"turnId":"v"}}` + "\n" + answer + end, []int64{11, 19}},
		{"completed first", answer + end, []int64{11}},
		{"late acknowledgement", answer + `{"id":7,"result":{"turnId":"v"}}` + "\n" + end, []int64{11}},
		{"rejected", `{"id":7,"error":{"code":-1}}` + "\n" + answer + end, []int64{11}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changes := make(chan turn.Update, 2)
			changes <- turn.Update{Seq: 11, Body: "Studio on Thursday"}
			changes <- turn.Update{Seq: 19, Body: "Wednesday", Note: true}
			close(changes)
			frames := make(chan []byte, 4)
			s := session{threadID: "t", turnID: "v", confirmed: true, updates: changes, frames: frames}
			s.out = writeFunc(func(b []byte) (int, error) {
				switch {
				case strings.Contains(string(b), `"id":6`):
					for _, key := range []string{`"method":"turn/steer"`, `"threadId":"t"`, `"expectedTurnId":"v"`, `"text":"Studio on Thursday"`} {
						if !strings.Contains(string(b), key) {
							t.Fatal(string(b))
						}
					}
					frames <- []byte(`{"id":6,"result":{"turnId":"v"}}`)
				case strings.Contains(string(b), `"id":7`):
					if !strings.Contains(string(b), "Forwarded topic context only") {
						t.Fatal("missing note label")
					}
					for line := range strings.Lines(tc.tail) {
						frames <- []byte(line)
					}
					close(frames)
				default:
					t.Fatalf("unexpected request %s", b)
				}
				return len(b), nil
			})
			if err := s.receive(0, nil); err != nil || s.answer != "Hello!" || !slices.Equal(s.accepted, tc.want) || s.scope.owner != "Studio on Thursday" {
				t.Fatalf("received %v, evidence %q, error %v", s.accepted, s.scope.owner, err)
			}
			for _, seq := range []int64{0, 10, 11} {
				if s.steer(8, turn.Update{Seq: seq, Body: "duplicate"}) == nil {
					t.Errorf("accepted duplicate or late sequence %d", seq)
				}
			}
		})
	}
}
