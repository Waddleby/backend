package inference

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"waddleby.local/waddleby/turn"
)

// The peer sends one stale call while steer is outstanding. Only the fresh
// booking following its acknowledgement may refer to the corrected date.
// The contract suite records these synthetic inputs, never real chat data.
func TestWireContract(t *testing.T) {
	t.Run("connector stages", checkInvestigationWire)
	const booking = `{"id":"fresh","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"new","tool":"record_booking","arguments":{"source":"calendar","title":"Studio","detail":"Thursday"}}}` + "\n"
	stale := strings.NewReplacer("fresh", "stale", "new", "old", "Thursday", "Wednesday").Replace(booking)
	changes := make(chan turn.Update, 1)
	changes <- turn.Update{Seq: 23, Body: "Studio on Thursday instead."}
	peer, writer := io.Pipe()
	var trace bytes.Buffer
	gate := make(chan struct{})
	var wg sync.WaitGroup
	defer wg.Wait()
	defer func() { _ = peer.Close() }()
	wg.Go(func() {
		defer func() { _ = writer.Close() }()
		_, _ = io.WriteString(writer, strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1)+start)
		select {
		case <-gate:
			_, _ = io.WriteString(writer, toolLifecycle("old", stale)+`{"id":6,"result":{"turnId":"v"}}`+"\n"+toolLifecycle("new", booking)+answer+end)
		case <-time.After(2 * time.Second):
			t.Error("no steer before timeout")
		}
	})
	s := session{interactive: true, scope: toolScope{Current: "Main Chat", Initiative: "Balanced", owner: "Studio on Wednesday."}, in: peer, tools: true, updates: changes}
	s.out = writeFunc(func(p []byte) (int, error) {
		if bytes.Contains(p, []byte(`"method":"turn/steer"`)) {
			close(gate)
		}
		return trace.Write(p)
	})
	text, err := s.play("Studio on Wednesday.")
	if err != nil || text != "Hello!" || len(s.accepted) != 1 || s.accepted[0] != 23 || len(s.proposals) != 1 || s.proposals[0].Detail != "Thursday" {
		t.Fatalf("turn %q, inputs %v, proposals %+v, error %v", text, s.accepted, s.proposals, err)
	}
	if dir := os.Getenv("WADDLEBY_CONTRACT_OUTPUT"); dir != "" {
		if err := os.WriteFile(filepath.Join(dir, "interactive.jsonl"), trace.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
