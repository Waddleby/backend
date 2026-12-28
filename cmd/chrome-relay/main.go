// Command chrome-relay starts Chrome on demand and guards its control connection.
// It is the only Waddleby program in the Chrome image.
package main

import (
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

func setting(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	token, err := os.ReadFile(setting("CHROME_TOKEN_FILE", "/run/secrets/chrome_token"))
	if err != nil || len(strings.TrimSpace(string(token))) < 32 {
		return errors.New("mount the chrome_token secret")
	}
	idle, err := time.ParseDuration(setting("CHROME_IDLE", "1m"))
	if err != nil {
		return err
	}
	chrome := browser.Chrome{
		Path:     setting("CHROME_PATH", "/usr/bin/google-chrome-stable"),
		Profile:  setting("CHROME_PROFILE", "/profile/chrome"),
		Proxy:    setting("CHROME_PROXY", "http://browser-proxy:3128"),
		Software: setting("CHROME_WEBGL", "software") == "software",
	}
	relay := &browser.Relay{Token: strings.TrimSpace(string(token)), Idle: idle, Start: chrome.Start}
	server := &http.Server{Addr: setting("CHROME_LISTEN", ":9333"), Handler: relay.Handler(), ReadHeaderTimeout: 5 * time.Second}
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
