package triage

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLocalModel(t *testing.T) {
	for _, vote := range []string{"ignore", "digest", "wake", "remember", "urgent", "send"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				t.Error("unexpected credential")
			}
			_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":"{\"votes\":{\"event_0\":\"%s\"}}"}}]}`, vote)
		}))
		decide, err := Model(srv.URL, "test", 0)
		if err != nil {
			t.Fatal(err)
		}
		out, err := decide(t.Context(), Batch{Items: []Item{{Source: "homeassistant", Text: "change"}}})
		srv.Close()
		if vote == "send" {
			if err == nil {
				t.Fatal("unknown vote accepted")
			}
		} else if err != nil || out.Answers["event_0"] != (Answer{Choice: vote}) {
			t.Fatal(out, err)
		}
	}
}

type failingTransport struct{ cause error }

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("private provider URL: %w", f.cause)
}

func TestDecisionTransportErrors(t *testing.T) {
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	local, err := Model("https://fixture.invalid", "fixture", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		http.DefaultTransport = failingTransport{cause}
		for _, decide := range []Decide{local, OpenAI("fixture", DefaultDecisionModel)} {
			_, err := decide(t.Context(), Batch{Items: []Item{{Source: "test", Text: "fixture"}}})
			if err != cause {
				t.Errorf("want bare %v, got %v", cause, err)
			}
		}
	}
}
