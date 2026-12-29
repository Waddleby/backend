package plan

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/turn"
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

// A wrong answer here loses updates or lets one of them block all others.
func TestProviderProblems(t *testing.T) {
	event := func(v obj) string { return "data: " + string(raw(v)) + "\n\n" }
	for name, tc := range map[string]struct {
		status  int
		header  http.Header
		body    string
		want    turn.Problem
		blocked bool
		wait    time.Duration
	}{
		"limit":            {429, nil, `{"error":{"code":"subscription_sharing_usage_limit_exceeded"}}`, turn.PlanLimit, true, 0},
		"limit with reset": {429, nil, `{"error":{"code":"subscription_sharing_usage_limit_exceeded","resets_in_seconds":7200}}`, turn.PlanLimit, true, 2 * time.Hour},
		"limit in stream":  {200, nil, event(obj{"type": "error", "error": obj{"code": "subscription_sharing_usage_limit_exceeded", "param": nil}}), turn.PlanLimit, true, 0},
		"revoked":          {401, nil, `{"detail":"no"}`, turn.SignedOut, true, 0},
		"blocked":          {403, nil, `{"detail":"no"}`, turn.Refused, true, 0},
		"unpaid":           {402, nil, `{}`, turn.PlanLimit, true, 0},
		"no route":         {404, nil, `{}`, turn.Outage, true, 0},
		"no model":         {400, nil, `{"error":{"code":"model_not_found","param":"model"}}`, turn.NoModel, true, 0},
		"outage":           {503, nil, `<html>`, turn.Outage, true, 0},
		"rate":             {429, http.Header{"Retry-After": {"60"}}, `{"error":{"code":"rate_limit_exceeded"}}`, turn.RateLimit, true, time.Minute},
		"bad request":      {400, nil, `{"error":{"code":"context_length_exceeded"}}`, turn.BadRequest, false, 0},
		"cut off":          {200, nil, event(obj{"type": "response.incomplete", "response": obj{"status": "incomplete"}}), turn.BadRequest, false, 0},
	} {
		mock(t, func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: tc.status, Header: tc.header, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})
		a := connection{Token: grant{Access: "synthetic"}}
		_, err := a.send(t.Context(), body("test", "low"), nil)
		p, blocked := turn.Trouble(err)
		if p.Problem != tc.want || blocked != tc.blocked || !errors.Is(err, turn.ErrProvider) {
			t.Error(name, p, blocked, err)
		}
		if tc.wait == 0 != p.Until.IsZero() || tc.wait > 0 && time.Until(p.Until).Round(time.Minute) != tc.wait {
			t.Error(name, "reset", p.Until)
		}
	}
	// A stream that breaks off may have run. It is no report from the provider.
	if _, err := stream(strings.NewReader("data: {}\n\n"), nil); !errors.Is(err, turn.ErrLost) || errors.Is(err, turn.ErrProvider) {
		t.Error("an unknown outcome counts as refused", err)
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
	if got := researchFailure(problem{Code: "sensitive", Param: "private"}.fail(403, nil)); got != "provider_403" {
		t.Fatal(got)
	}
	if got := researchFailure(problem{Code: "rate_limit_exceeded"}.fail(200, nil)); got != "rate_limit_exceeded" {
		t.Fatal(got)
	}
}
