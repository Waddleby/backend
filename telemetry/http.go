package telemetry

import (
	"net/http"
	"strings"
)

type response struct {
	http.ResponseWriter
	code int
}

// Preserve ResponseController deadlines and WebSocket upgrades.
func (w *response) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *response) WriteHeader(code int) {
	if w.code == 0 && (code >= 200 || code == 101) {
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}
func (w *response) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func httpOperation(path string) string {
	switch {
	case path == "/readyz":
		return "http_ready"
	case path == "/v1/chat/socket":
		return "http_socket"
	case strings.HasPrefix(path, "/v1/hooks/"):
		return "http_hooks"
	case strings.HasPrefix(path, "/v1/chat/voice"), strings.HasPrefix(path, "/v1/chat/calls"):
		return "http_voice"
	case strings.HasPrefix(path, "/v1/chat/files"):
		return "http_files"
	case strings.HasPrefix(path, "/v1/chat"):
		return "http_chat"
	case strings.HasPrefix(path, "/v1/settings"):
		return "http_settings"
	case strings.HasPrefix(path, "/v1/pair"), strings.HasPrefix(path, "/auth/"):
		return "http_auth"
	default:
		return "http_other"
	}
}
func (m *Metrics) HTTP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		op := httpOperation(r.URL.Path)
		out := &response{ResponseWriter: w}
		if op == "http_socket" {
			// The handler owns an upgraded connection until disconnect. Count
			// only handshake failures here, outside HTTP latency histograms.
			next.ServeHTTP(out, r)
			if out.code != http.StatusSwitchingProtocols {
				m.Count(op, httpStatus(out.code))
			}
			return
		}
		span := m.Begin(op)
		result := "5xx"
		defer func() { span.End(result) }()
		next.ServeHTTP(out, r)
		result = httpStatus(out.code)
	})
}

func httpStatus(code int) string {
	switch code / 100 {
	case 3:
		return "3xx"
	case 4:
		return "4xx"
	case 5:
		return "5xx"
	default:
		return "2xx"
	}
}
