package connector

import (
	"testing"
	"time"
)

func TestManifestBoundary(t *testing.T) {
	// Only Discord sends through this type, after its review in the gateway.
	write := func(operation string) Write {
		w := Write{ID: "review", Operation: operation, Deadline: time.Now().Add(time.Second), Binding: Binding{Message: "request", Expires: time.Now().Add(time.Minute).Unix()}}
		w.Digest = w.Fingerprint("discord", "owner")
		return w
	}
	if !write("create_message").Authorized("discord", "owner", time.Now()) {
		t.Fatal("supported operation missing")
	}
	if write("create_email").Authorized("discord", "owner", time.Now()) {
		t.Fatal("signed unsupported write")
	}
	changed := write("create_message")
	changed.Body = "something else"
	if changed.Authorized("discord", "owner", time.Now()) {
		t.Fatal("ran other words than the approved ones")
	}
}

func TestCriticalScope(t *testing.T) {
	e := Event{ID: "first", Text: "incident", Critical: true}
	if !e.Valid() {
		t.Fatal("standalone incident")
	}
	e.Items = []Observation{{ID: "second", Text: "routine", Resource: "sample", Version: "1", At: time.Now()}}
	if e.Valid() {
		t.Fatal("a batch cannot promote unrelated observations")
	}
	e.Critical = false
	e.Items[0].Critical = true
	if !e.Valid() {
		t.Fatal("per-item incident")
	}
}
