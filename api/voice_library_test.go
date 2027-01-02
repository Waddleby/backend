package api

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestRecoverVoiceAfterTimeout(t *testing.T) {
	posts := 0
	v := liveVoice{URL: OpenAIVoice, Model: LiveModel, transport: fakeLive(func(r *http.Request) (*http.Response, error) {
		if r.Method == "POST" {
			posts++
			return nil, context.DeadlineExceeded
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"other","prompt":"calm","name":"unrelated"},{"name":"Waddleby custom-ours","prompt":"calm","id":"found"}]}`))}, nil
	})}
	target := generatedVoice{Choice: voiceChoice{ID: "custom-ours"}, Prompt: "calm"}
	for _, first := range []bool{true, false} {
		id, err := v.obtain(t.Context(), target, first)
		if err != nil || id != "found" || posts != 1 {
			t.Fatal("failed to reconcile", err)
		}
	}
}
