package codex

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// The contract runner verifies both worker profiles against generated schemas.
// Keep the recorder in test code so production turns cannot create traces.
func TestWireContract(t *testing.T) {
	dir := os.Getenv("WADDLEBY_CONTRACT_OUTPUT")
	if dir == "" {
		t.Skip("run via contracts/check.mjs")
	}
	peer := fixturePeer(t)
	for _, profile := range []string{"triage", "observe"} {
		t.Run(profile, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, peer, "normal")
			cmd.Env = []string{}
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			var trace bytes.Buffer
			s := session{in: bufio.NewScanner(out), out: io.MultiWriter(in, &trace),
				observe: profile == "observe", proposals: make(map[string]string)}
			_, err = s.exchange("Supplier confirmed Thursday")
			_ = in.Close()
			waitErr := cmd.Wait()
			if err != nil || waitErr != nil {
				t.Fatalf("exchange: %v, peer: %v", err, waitErr)
			}
			if err := os.WriteFile(filepath.Join(dir, profile+".jsonl"), trace.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
		})
	}
}
