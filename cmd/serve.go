package cmd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/pprof"
	"net/netip"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"
)

const privateAddr = "127.0.0.1:8080"

func probeCmd() *cobra.Command {
	c := &cobra.Command{Use: "probe", Short: "Check local service readiness", Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			var cfg struct {
				Role string `mapstructure:"role"`
			}
			if err := load(c, &cfg); err != nil {
				return err
			}
			switch cfg.Role {
			case "api", "gateway", "worker", "agent", "triage", "browser-proxy":
				return probe(c.Context(), cfg.Role, http.DefaultClient)
			default:
				return errors.New("expected role api, gateway, worker, agent, triage or browser-proxy")
			}
		},
	}
	c.Flags().String("role", "api", "Expected service role")
	return c
}

func probe(ctx context.Context, role string, client *http.Client) error {
	ctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+privateAddr+"/readyz", nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent || resp.Header.Get("X-Waddleby-Role") != role {
		return fmt.Errorf("%s is not ready", role)
	}
	return nil
}

func readiness(role string, ready func(context.Context) bool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		w.Header().Set("X-Waddleby-Role", role)
		if !ready(ctx) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

// Serve only explicitly selected handlers. In particular, net/http/pprof
// registers handlers on DefaultServeMux, which must never serve the API.
func profiles() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /debug/pprof/", pprof.Index)
	mux.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("GET /debug/pprof/trace", pprof.Trace)
	return mux
}

// Bind all listeners before accepting work. Any listener failure stops the
// role. Join HTTP and role goroutines before closing the bus and database.
func serve(ctx context.Context, addr string, handler http.Handler, profile, metricsAddr string, metrics http.Handler, run func(context.Context) error) error {
	if metricsAddr != "" {
		addr, err := privateMetricsAddress(metricsAddr)
		if err != nil {
			return err
		}
		if metrics == nil {
			return startupError{hint: "missing metrics handler"}
		}
		metricsAddr = addr
	}
	if profile != "" {
		endpoint, err := netip.ParseAddrPort(profile)
		if err != nil || !endpoint.Addr().IsLoopback() {
			return startupError{hint: "pprof-addr requires a loopback IP and port"}
		}
	}
	if handler == nil {
		return startupError{hint: "missing service handler"}
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return startupError{err, "cannot bind service listener"}
	}
	defer func() { _ = listener.Close() }()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	group, ctx := errgroup.WithContext(ctx)
	var diagnostics net.Listener
	if metricsAddr != "" {
		diagnostics, err = net.Listen("tcp", metricsAddr)
		if err != nil {
			return startupError{err, "cannot bind metrics listener"}
		}
		defer func() { _ = diagnostics.Close() }()
	}
	if profile != "" {
		debug, err := net.Listen("tcp", profile)
		if err != nil {
			return startupError{err, "cannot bind profiling listener"}
		}
		defer func() { _ = debug.Close() }()
		group.Go(func() error { return serveHTTP(ctx, debug, profiles(), profileListener) })
	}
	if diagnostics != nil {
		group.Go(func() error { return serveHTTP(ctx, diagnostics, metrics, metricsListener) })
	}
	group.Go(func() error { return serveHTTP(ctx, listener, handler, serviceListener) })
	if run != nil {
		group.Go(func() error {
			err := run(ctx)
			if err == nil {
				cancel()
			}
			return err
		})
	}
	return group.Wait()
}

type listenerKind int

const (
	serviceListener listenerKind = iota
	profileListener
	metricsListener
)

func serveHTTP(ctx context.Context, listener net.Listener, handler http.Handler, kind listenerKind) error {
	// Cancel profiles immediately. Ordinary requests drain before cancellation.
	parent := ctx
	var writeTimeout time.Duration
	if kind == serviceListener {
		parent = context.WithoutCancel(ctx)
		writeTimeout = 25 * time.Second
	}
	base, stop := context.WithCancel(parent)
	defer stop()
	server := &http.Server{
		Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 12 * time.Second,
		WriteTimeout: writeTimeout, IdleTimeout: time.Minute, MaxHeaderBytes: 8192,
		BaseContext: func(net.Listener) context.Context { return base },
	}
	if kind == metricsListener {
		server.ReadTimeout = 5 * time.Second
		server.WriteTimeout = 10 * time.Second
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		if kind == metricsListener {
			_ = server.Close()
			err := <-done
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		}
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := server.Shutdown(shutdown)
		if err != nil {
			_ = server.Close()
		}
		if e := <-done; !errors.Is(e, http.ErrServerClosed) {
			return errors.Join(err, e)
		}
		return err
	}
}

// The Compose overlay pins a dedicated, internal interface. Never fall
// back to all interfaces if the operator forgot to attach that network.
func privateMetricsAddress(value string) (string, error) {
	invalid := startupError{hint: "metrics-addr requires a loopback or private IP and port"}
	if port, ok := strings.CutPrefix(value, "metrics0:"); ok {
		device, err := net.InterfaceByName("metrics0")
		if err != nil {
			return "", invalid
		}
		addrs, err := device.Addrs()
		if err != nil {
			return "", invalid
		}
		for _, a := range addrs {
			if ip, ok := a.(*net.IPNet); ok && ip.IP.To4() != nil && ip.IP.IsPrivate() {
				value = net.JoinHostPort(ip.IP.String(), port)
				break
			}
		}
	}
	ep, err := netip.ParseAddrPort(value)
	if err != nil || ep.Port() == 0 || (!ep.Addr().IsLoopback() && !ep.Addr().IsPrivate()) {
		return "", invalid
	}
	return value, nil
}
