package plan

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

type mockTransport func(*http.Request) (*http.Response, error)

func (m mockTransport) RoundTrip(r *http.Request) (*http.Response, error) { return m(r) }
func mock(t *testing.T, fn mockTransport) {
	t.Helper()
	old := client
	client = &http.Client{Transport: fn, CheckRedirect: old.CheckRedirect}
	t.Cleanup(func() { client = old })
}
func body(prompt, effort string) obj {
	return obj{"model": model, "store": false, "stream": true, "reasoning": obj{"effort": effort}, "input": []any{message(prompt)}}
}

func TestOfficialHTTPBoundary(t *testing.T) {
	a := connection{Token: grant{Access: "synthetic"}, session: "pip-test"}
	n := 0
	mock(t, func(r *http.Request) (*http.Response, error) {
		n++
		if r.Header.Get("Authorization") != "Bearer synthetic" {
			t.Fatal("unexpected authorization")
		}
		var b string
		switch r.Method + " " + r.URL.String() {
		case "GET " + api + "/models":
			b = `{"models":[{"slug":"hidden","visibility":"hide"},{"slug":"gpt-6.3-astra","visibility":"list"}]}`
		case "POST " + api + "/responses":
			data, e := io.ReadAll(r.Body)
			if r.Header.Get("Session-Id") != "pip-test" {
				t.Fatal("a new connection would miss the prompt cache")
			}
			if e != nil || strings.Contains(string(data), "synthetic") || r.Header.Get("Accept") != "text/event-stream" {
				t.Fatal("unexpected request")
			}
			b = "data: " + string(raw(obj{"type": "response.completed", "response": obj{"model": model, "id": "test", "status": "completed", "output": []obj{{"type": "message", "content": []obj{{"type": "output_text", "text": "OK"}}}}, "usage": obj{"total_tokens": 64}}})) + "\n\n"
		default:
			t.Fatal("unapproved service")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(b))}, nil
	})
	names, err := a.models(t.Context())
	if err != nil || !slices.Equal(names, []string{model}) {
		t.Fatal("bad catalog")
	}
	res, err := a.send(t.Context(), body("test", "low"), nil)
	if err != nil || res.text() != "OK" || n != 2 {
		t.Fatal("bad response")
	}
}
func TestMissingConsentAndLimit(t *testing.T) {
	n := 0
	mock(t, func(r *http.Request) (*http.Response, error) {
		n++
		return &http.Response{StatusCode: 429, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"subscription_sharing_usage_limit_exceeded","message":"private diagnostic"}}`))}, nil
	})
	a := connection{Token: grant{Access: "synthetic", Scope: "openid"}, Until: time.Now().Add(time.Hour)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := a.authorize(ctx, "unused"); err == nil || n != 0 {
		t.Fatal("missing consent must stop requests")
	}
	a.Token.Scope = permission
	if err := a.authorize(ctx, "unused"); err != nil {
		t.Fatal(err)
	}
	_, err := a.send(ctx, body("test", "low"), nil)
	if err == nil || !strings.Contains(err.Error(), "429") || strings.Contains(err.Error(), "private") || n != 1 {
		t.Fatal("unexpected retry, leak or missing error")
	}
}

func TestStreamCompactEnd(t *testing.T) {
	first := "data: " + string(raw(obj{"type": "response.output_item.done", "output_index": 0, "item": obj{"type": "message", "content": []obj{{"type": "output_text", "text": "ready"}}}})) + "\n\n"
	last := "data: " + string(raw(obj{"type": "response.completed", "response": obj{"id": "r", "status": "completed", "usage": obj{"total_tokens": 10}}})) + "\n\n"
	r, err := stream(strings.NewReader(first+last), nil)
	if err != nil || r.text() != "ready" {
		t.Fatal("lost output", err)
	}
	if _, err = stream(strings.NewReader(first+first+last), nil); err == nil {
		t.Fatal("duplicated item accepted")
	}
}

func TestResearchFailureSanitization(t *testing.T) {
	if got := researchFailure(problem{Code: "sensitive", Param: "private"}.fail(403)); got != "provider_403" {
		t.Fatal(got)
	}
	if got := researchFailure(problem{Code: "rate_limit_exceeded"}.fail(200)); got != "rate_limit_exceeded" {
		t.Fatal(got)
	}
}
