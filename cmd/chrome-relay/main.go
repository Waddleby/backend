// Command chrome-relay starts Chrome on demand and guards its control connection.
// It is the only Waddleby program in the Chrome image.
package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"waddleby.local/waddleby/browser"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	if err := run(); err != nil {
		slog.Error("chrome relay stopped", "reason", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	// Up to beta.16 another container had this name and this setting.
	if os.Getenv("WADDLEBY_BROWSER_CDP_URL") != "" {
		return errors.New("WADDLEBY_BROWSER_CDP_URL belongs to the container browser-control, not to browser. Move it there, together with any network you added")
	}
	token, err := os.ReadFile("/run/secrets/chrome_token")
	if err != nil || len(strings.TrimSpace(string(token))) < 32 {
		return errors.New("mount the chrome_token secret")
	}
	chrome := browser.Chrome{
		Path:    "/usr/bin/google-chrome-stable",
		Profile: "/profile/chrome",
		Proxy:   cmp.Or(os.Getenv("CHROME_PROXY"), "http://browser-proxy:3128"),
	}
	relay := &browser.Relay{Token: strings.TrimSpace(string(token)), Idle: time.Minute, Start: chrome.Start, Ready: browser.Sandboxed}
	if err := relay.Ready(ctx); err != nil {
		// It isn't healthy until this works. The rest of Waddleby goes on.
		slog.Error("chrome can't start here", "reason", err)
	}
	server := &http.Server{Addr: ":9333", Handler: relay.Handler(), ReadHeaderTimeout: 5 * time.Second}
	failed := make(chan error, 1)
	go func() { failed <- server.ListenAndServe() }()
	select {
	case err = <-failed:
	case <-ctx.Done():
	}
	_ = server.Close()
	relay.Close()
	return err
}
