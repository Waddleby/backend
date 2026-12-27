package telemetry

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

func TestServicePrivacy(t *testing.T) {
	const secret = "SENTINEL-ACCOUNT-PATH"
	var logs bytes.Buffer
	m := New("api", &logs)
	m.NATS(func() bool { return true }, func() uint64 { return 3 })
	handler := m.HTTP(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(403) }))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/hooks/"+secret+"/"+secret, nil))
	for range 20 {
		m.Warn("claim", errors.New(secret))
	}
	m.log.Warn("mock", "error", errors.New(secret), "attempt", secret)
	m.Count(secret, secret)
	m.BeginClock("clock_hold", secret).End("closed")
	m.BeginClock("clock_wait", "attachment").End("ok")
	data := scrape(t, m.Handler())
	if strings.Contains(data+logs.String(), secret) || strings.Count(logs.String(), "operation failed") != 1 {
		t.Fatal("private or repeated warning")
	}
	for _, want := range []string{
		`waddleby_sync_clock_duration_seconds_count{phase="clock_hold",writer="other"} 1`,
		`waddleby_sync_clock_duration_seconds_count{phase="clock_wait",writer="attachment"} 1`,
		"go_goroutines ", "waddleby_nats_connected 1", "waddleby_nats_reconnects_total 3",
		`waddleby_operations_total{operation="http_hooks",outcome="4xx"} 1`,
		`waddleby_operations_total{operation="claim",outcome="error"} 20`,
		`waddleby_operations_in_flight{operation="http_hooks"} 0`,
	} {
		if !strings.Contains(data, want) {
			t.Error("missing", want)
		}
	}
}

func TestRoleMetrics(t *testing.T) {
	m := New("agent", io.Discard)
	m.Inference(turn.Metrics{Role: turn.Wren, Cache: turn.CacheUse{Input: 6, Cached: 1, Prefix: "sensitive"}, Model: "sensitive-model", Tokens: 12, Input: 10, Cached: 4, Output: 2, FirstEventMS: 80, ProviderRetries: 1})
	m.Slots("capacity", 4)
	m.Begin("plan").End(Reason(context.DeadlineExceeded))
	data := scrape(t, m.Handler())
	if strings.Contains(data, "sensitive") || strings.Contains(data, "waddleby_gateway_") {
		t.Fatal("crossed service boundary")
	}
	for _, want := range []string{
		`waddleby_model_tokens_total{kind="total",role="wren"} 12`,
		`waddleby_model_tokens_total{kind="cached",role="wren"} 4`,
		`waddleby_model_tokens_total{kind="first_input",role="wren"} 6`,
		`waddleby_model_tokens_total{kind="first_cached",role="wren"} 1`,
		`waddleby_operations_total{operation="plan",outcome="timeout"} 1`,
		`waddleby_slots{lane="capacity"} 4`,
		"waddleby_model_first_event_seconds_count 1", "waddleby_model_retries_total 1",
	} {
		if !strings.Contains(data, want) {
			t.Error("missing", want)
		}
	}
}

func TestWorkerFailureBaseline(t *testing.T) {
	data := scrape(t, New("worker", io.Discard).Handler())
	for _, series := range []string{
		`operation="settlement",outcome="commit_failed"`,
		`operation="event",outcome="failed"`,
		`operation="recovery_lookup",outcome="timeout"`,
	} {
		if !strings.Contains(data, "waddleby_operations_total{"+series+"} 0\n") {
			t.Error("missing baseline", series)
		}
	}
}
