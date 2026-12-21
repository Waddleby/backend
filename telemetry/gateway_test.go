package telemetry

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func scrape(t *testing.T, h http.Handler) string {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("bad scrape: %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	return w.Body.String()
}

func TestBoundedGatewaySignals(t *testing.T) {
	var log bytes.Buffer
	m := New("gateway", &log)
	h := m.Handler()
	timer := m.Request("call_mcp_tool")
	if !strings.Contains(scrape(t, h), `waddleby_gateway_in_flight{operation="call"} 1`) {
		t.Fatal("missing active request")
	}
	timer.Finish("canceled")
	for i := range 500 {
		private := fmt.Sprintf("sentinel%d", i)
		m.Request(private).Finish(private)
		m.Provider(private, false).Finish(private)
		m.Transport(private)
		m.Review(private)
	}
	m.Review("unconfirmed")
	data := scrape(t, h)
	if strings.Contains(data+log.String(), "sentinel") {
		t.Fatal("private input in telemetry")
	}
	for _, line := range []string{
		`waddleby_gateway_in_flight{operation="call"} 0`,
		`waddleby_gateway_requests_total{operation="call",outcome="canceled"} 1`,
		`waddleby_gateway_requests_total{operation="other",outcome="unavailable"} 500`,
		`waddleby_gateway_provider_attempts_total{outcome="unavailable",service="other"} 500`,
		`waddleby_gateway_review_outcomes_total{state="unconfirmed"} 1`,
		`waddleby_gateway_duration_seconds_bucket{operation="other",le="+Inf"} 500`,
		`waddleby_gateway_duration_seconds_count{operation="other"} 500`,
	} {
		if !strings.Contains(data, line+"\n") {
			t.Error("missing", line)
		}
	}
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	if len(lines) > 4 || len(lines) == 0 {
		t.Fatalf("warning count %d", len(lines))
	}
	for _, line := range lines {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil || entry["component"] != "gateway" || entry["service"] != "gateway" {
			t.Fatal("invalid log entry")
		}
	}
	for _, path := range []string{"/", "/readyz", "/debug/pprof/", "/v1/chat"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 404 {
			t.Errorf("unexpected metrics route %s", path)
		}
	}
}
func TestConcurrentScrapes(t *testing.T) {
	m := New("worker", io.Discard)
	h := m.Handler()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 1000 {
				m.RPC().Finish("ok")
			}
		})
	}
	for range 5 {
		scrape(t, h)
	}
	wg.Wait()
	if !strings.Contains(scrape(t, h), `waddleby_gateway_requests_total{operation="rpc",outcome="ok"} 4000`) {
		t.Fatal("lost request")
	}
}
func BenchmarkObserveGateway(b *testing.B) {
	m := New("gateway", io.Discard)
	for b.Loop() {
		m.Request("call_mcp_tool").Finish("ok")
	}
}
