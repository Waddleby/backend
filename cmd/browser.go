package cmd

import (
	"context"
	"errors"
	"net/http"
	"os"
	"time"

	"github.com/spf13/cobra"

	"waddleby.local/waddleby/browser"
	"waddleby.local/waddleby/telemetry"
)

// The proxy is Chrome's only way out. It needs no secret, bus or database.
func browserProxyCmd() *cobra.Command {
	c := &cobra.Command{Use: "browser-proxy", Short: "Let the optional browser reach the public web only", Args: cobra.NoArgs}
	c.Flags().String("browser-proxy-addr", ":3128", "Address that the Chrome container connects to")
	c.Flags().String("browser-blocked-networks", "", "More networks to refuse, as comma-separated CIDRs")
	c.RunE = func(c *cobra.Command, _ []string) error {
		telemetry.InstallLogger("browser-proxy", os.Stderr)
		var cfg struct {
			Addr    string `mapstructure:"browser-proxy-addr"`
			Blocked string `mapstructure:"browser-blocked-networks"`
		}
		if err := load(c, &cfg); err != nil {
			return startupError{err, "check environment variable types"}
		}
		blocked, err := browser.ParseBlocked(cfg.Blocked)
		if err != nil {
			return startupError{err, "browser-blocked-networks needs CIDRs such as 203.0.113.7/32"}
		}
		return serveProxy(c.Context(), cfg.Addr, browser.NewProxy(blocked).Handler())
	}
	return c
}

// Pages keep connections open for hours, so only the request header has a limit.
func serveProxy(ctx context.Context, addr string, handler http.Handler) error {
	ready := readiness("browser-proxy", func(context.Context) bool { return true })
	server := &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 64 << 10}
	return serve(ctx, privateAddr, ready, "", "", nil, func(ctx context.Context) error {
		failed := make(chan error, 1)
		go func() { failed <- server.ListenAndServe() }()
		select {
		case err := <-failed:
			return startupError{err, "cannot bind the browser proxy"}
		case <-ctx.Done():
			_ = server.Close()
			if err := <-failed; !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		}
	})
}
