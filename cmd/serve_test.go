package cmd

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"waddleby.local/waddleby/telemetry"
)

func TestMetricsIsolation(t *testing.T) {
	service := readiness("api", func(context.Context) bool { return true })
	metrics := telemetry.New("api", io.Discard).Handler()
	for _, tc := range []struct {
		handler http.Handler
		path    string
		code    int
	}{
		{service, "/metrics", 404}, {profiles(), "/metrics", 404},
		{metrics, "/metrics", 200}, {metrics, "/readyz", 404}, {metrics, "/debug/pprof/", 404},
	} {
		w := httptest.NewRecorder()
		tc.handler.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != tc.code {
			t.Errorf("%s: status %d", tc.path, w.Code)
		}
	}
	for _, addr := range []string{"metrics.example:8080", "192.0.2.10:9091", "0.0.0.0:9091", "[::]:9091", "127.0.0.1:0"} {
		if err := serve(t.Context(), ":0", service, "", addr, metrics, nil); err == nil || !strings.Contains(err.Error(), "metrics-addr") {
			t.Fatalf("unexpected result for %s: %v", addr, err)
		}
	}
}
