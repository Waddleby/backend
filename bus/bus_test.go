package bus

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"waddleby.local/waddleby/turn"
)

func TestSnapshotAssembly(t *testing.T) {
	raw := make([]byte, partSize+12)
	key := fmt.Sprintf("%x", sha256.Sum256(raw))
	part := func(off int) *nats.Msg {
		m := nats.NewMsg("test")
		m.Header.Set("Snapshot", key)
		m.Header.Set("Size", strconv.Itoa(len(raw)))
		m.Header.Set("Offset", strconv.Itoa(off))
		m.Data = raw[off:min(off+partSize, len(raw))]
		return m
	}
	var stream transfer
	if _, bad := stream.receive(part(partSize)); !bad {
		t.Fatal("accepted missing first part")
	}
	if data, bad := stream.receive(part(0)); bad || data != nil {
		t.Fatal("published incomplete state")
	}
	raw[partSize]++
	if _, bad := stream.receive(part(partSize)); !bad {
		t.Fatal("accepted wrong digest")
	}
	raw[partSize]--
	stream.receive(part(0))
	if data, bad := stream.receive(part(partSize)); bad || !slices.Equal(data, raw) {
		t.Fatal("failed to resync")
	}
}

func TestSteeringBurst(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	changes := make(chan turn.Update, 32)
	handle := steeringHandler(changes, cancel)
	send := func(seq int64) {
		t.Helper()
		raw, err := json.Marshal(turn.Update{Seq: seq, Body: "update", Note: seq%2 == 0})
		if err != nil {
			t.Fatal(err)
		}
		handle(&nats.Msg{Data: raw})
	}
	for seq := int64(1); seq <= 33; seq++ {
		send(seq)
	}
	if ctx.Err() != nil {
		t.Fatal("a full steering buffer cancelled inference")
	}
	for seq := int64(1); seq <= 32; seq++ {
		select {
		case u := <-changes:
			if u.Seq != seq || u.Note != (seq%2 == 0) {
				t.Fatalf("update %d: %+v", seq, u)
			}
		default:
			t.Fatalf("missing update %d", seq)
		}
	}
	send(34)
	if len(changes) != 0 {
		t.Fatal("steered past a deferred input")
	}
	handle(&nats.Msg{Data: []byte("stop")})
	if ctx.Err() == nil {
		t.Fatal("stop ignored during overflow")
	}
}

func TestPreviewBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var seen []string
		s := prefixStream{send: func(part string) error { seen = append(seen, part); return nil }}
		for i, delta := range []string{"A", "B", "C", "D"} {
			if i == 2 {
				time.Sleep(40 * time.Millisecond)
			}
			if err := s.append(delta); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.flush(); err != nil {
			t.Fatal(err)
		}
		if err := s.flush(); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(seen, []string{"A", "ABC", "ABCD"}) {
			t.Fatal(seen)
		}
		if err := s.append(strings.Repeat("x", (32<<10)-len("ABCD"))); err != nil {
			t.Fatal(err)
		}
		if err := s.append("x"); err == nil {
			t.Fatal("oversized prefix accepted")
		}
	})
}

func TestNoAdmissionWithoutCapacity(t *testing.T) {
	if err := (&Bus{}).Serve(context.Background(), 0, nil, nil); err == nil {
		t.Fatal("zero capacity accepted")
	}
}

func TestPreviewFailure(t *testing.T) {
	want := errors.New("offline")
	s := prefixStream{send: func(string) error { return want }}
	if err := s.append("start"); !errors.Is(err, want) {
		t.Fatal(err)
	}
}

func TestPreviewReconnect(t *testing.T) {
	var delivered string
	s := prefixStream{send: func(string) error { return nats.ErrReconnectBufExceeded }}
	if err := s.append("start"); err != nil {
		t.Fatal("lost preview aborted inference", err)
	}
	s.send = func(prefix string) error { delivered = prefix; return nil }
	if err := s.flush(); err != nil || delivered != "start" {
		t.Fatal("last prefix lost after reconnect", delivered, err)
	}
}
