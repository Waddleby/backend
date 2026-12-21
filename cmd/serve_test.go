package cmd

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"waddleby.local/waddleby/telemetry"
)

type localHandler struct{ http.Handler }

func (h localHandler) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec.Result(), nil
}

func TestRoleProbe(t *testing.T) {
	ok := false
	h := readiness("worker", func(context.Context) bool { return ok })
	client := &http.Client{Transport: localHandler{h}}
	if probe(t.Context(), "worker", client) == nil {
		t.Fatal("unready worker passed")
	}
	ok = true
	if probe(t.Context(), "agent", client) == nil {
		t.Fatal("agent probe accepted worker")
	}
	if err := probe(t.Context(), "worker", client); err != nil {
		t.Fatal(err)
	}
}

func TestProfilerIsolation(t *testing.T) {
	h := readiness("agent", func(context.Context) bool { return true })
	for _, tc := range []struct {
		h    http.Handler
		want int
	}{{h, 404}, {profiles(), 200}} {
		rec := httptest.NewRecorder()
		tc.h.ServeHTTP(rec, httptest.NewRequest("GET", "/debug/pprof/", nil))
		if rec.Code != tc.want {
			t.Errorf("status %d want %d", rec.Code, tc.want)
		}
	}
	for _, addr := range []string{":6060", "0.0.0.0:6060", "[::]:123", "example.org:8081"} {
		if err := serve(t.Context(), "", h, addr, "", nil, nil); err == nil || err.Error() != "pprof-addr requires a loopback IP and port" {
			t.Errorf("%q got %v", addr, err)
		}
	}
}

// No TCP sockets are required to exercise net/http's shutdown and accept errors.
type testListener struct {
	closed  chan struct{}
	waiting chan struct{}
	once    sync.Once
}

func (l *testListener) Accept() (net.Conn, error) {
	close(l.waiting)
	<-l.closed
	return nil, net.ErrClosed
}
func (l *testListener) Close() error   { l.once.Do(func() { close(l.closed) }); return nil }
func (l *testListener) Addr() net.Addr { return &net.TCPAddr{} }

func TestServerLifetime(t *testing.T) {
	for _, wantFailure := range []bool{false, true} {
		l := &testListener{closed: make(chan struct{}), waiting: make(chan struct{})}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- serveHTTP(ctx, l, http.NewServeMux(), serviceListener) }()
		<-l.waiting
		if wantFailure {
			_ = l.Close()
		} else {
			cancel()
		}
		err := <-done
		cancel()
		if wantFailure && !errors.Is(err, net.ErrClosed) || !wantFailure && err != nil {
			t.Fatalf("failure=%v err=%v", wantFailure, err)
		}
	}
}

type drainListener struct {
	net.Listener
	closed chan struct{}
}

func (l *drainListener) Close() error {
	close(l.closed)
	return l.Listener.Close()
}

func TestDrainActiveRequest(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := &drainListener{Listener: listener, closed: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		// Shutdown closes the listener before waiting for handlers.
		<-l.closed
		if err := r.Context().Err(); err != nil {
			t.Error("interrupted request", err)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	go func() { done <- serveHTTP(ctx, l, h, serviceListener) }()
	resp, err := (&http.Client{Timeout: 4 * time.Second}).Get("http://" + l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatal(resp.Status)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestCancelActiveProfile(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		select {
		case <-r.Context().Done():
			w.WriteHeader(http.StatusNoContent)
		case <-time.After(2 * time.Second):
			t.Error("profile held up service shutdown")
		}
	})
	go func() { done <- serveHTTP(ctx, listener, h, profileListener) }()
	resp, err := (&http.Client{Timeout: 4 * time.Second}).Get("http://" + listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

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

func TestMetricsFlagAllServices(t *testing.T) {
	for _, name := range []string{"api", "agent", "worker", "triage"} {
		cmd, _, err := NewRootCmd().Find([]string{name})
		if err != nil || cmd.Flags().Lookup("metrics-addr") == nil {
			t.Fatalf("missing metrics configuration for %s", name)
		}
		if cmd.Flags().Lookup("metrics-addr").DefValue != "" {
			t.Fatal("metrics enabled by default", name)
		}
	}
}
