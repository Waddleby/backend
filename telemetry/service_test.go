package telemetry

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
