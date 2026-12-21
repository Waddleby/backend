package api

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/telemetry"
)

func TestSocketTelemetry(t *testing.T) {
	m := telemetry.New("api", io.Discard)
	api := New(&chat.Store{})
	api.Metrics = m
	h := m.HTTP(api.Handler(strings.Repeat("a", 64)))
	req := httptest.NewRequest("GET", "/v1/chat/socket", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatalf("expected a rejected upgrade, got %d", w.Code)
	}
	server := httptest.NewServer(h)
	defer server.Close()
	conn := openFeed(t, server)
	_ = conn.CloseNow()
	api.Shutdown()
	out := httptest.NewRecorder()
	m.Handler().ServeHTTP(out, httptest.NewRequest("GET", "/metrics", nil))
	for _, want := range []string{`waddleby_operations_total{operation="http_socket",outcome="4xx"} 1`, `waddleby_operations_total{operation="socket",outcome="closed"} 1`} {
		if !strings.Contains(out.Body.String(), want+"\n") {
			t.Error("missing", want)
		}
	}
	if strings.Contains(out.Body.String(), `waddleby_operation_duration_seconds_count{operation="http_socket"}`) {
		t.Error("socket lifetime counted as HTTP latency")
	}
}
