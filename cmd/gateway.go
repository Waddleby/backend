package cmd

import (
	"cmp"
	"context"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"

	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"
	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/gateway"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/telemetry"
)

type gatewayConfig struct {
	Connection     connection      `mapstructure:",squash"`
	Profile        string          `mapstructure:"pprof-addr"`
	MetricsAddr    string          `mapstructure:"metrics-addr"`
	Zone           string          `mapstructure:"timezone"`
	Providers      map[string]bool `mapstructure:"connections"`
	WebOrigin      string          `mapstructure:"web-origin"`
	GoogleRedirect string          `mapstructure:"google-redirect-uri"`
	SlackRedirect  string          `mapstructure:"slack-redirect-uri"`
}

func gatewayCmd() *cobra.Command {
	c := service("gateway", "Run connector policy, provider sessions and MCP tools", runGateway)
	c.Flags().String("timezone", "Europe/Zurich", "Time zone for connector previews")
	for _, id := range []string{"github", "linear", "notion", "homeassistant", "slack"} {
		c.Flags().Bool("connections."+id, true, "Offer "+id+" in web settings")
	}
	c.Flags().Bool("connections.t3code", true, "Offer T3 Code, to follow coding threads in web settings")
	c.Flags().Bool("connections.discord", true, "Offer the unofficial Discord connector in web settings (personal account risk)")
	c.Flags().String("web-origin", "", "Address where you open Waddleby. Google and Slack return to it after sign-in")
	c.Flags().String("google-redirect-uri", "", "Replaced by --web-origin")
	c.Flags().String("slack-redirect-uri", "", "Replaced by --web-origin")

	return c
}

// origin is the address below which Google and Slack return. The former
// settings held a complete callback each. They still stand in for the origin
// in this release, but can no longer point somewhere else.
func (cfg gatewayConfig) origin() (string, error) {
	origin := cfg.WebOrigin
	for _, old := range []struct{ name, value, path string }{
		{"WADDLEBY_GOOGLE_REDIRECT_URI", cfg.GoogleRedirect, "/oauth/google/callback"},
		{"WADDLEBY_SLACK_REDIRECT_URI", cfg.SlackRedirect, "/oauth/slack/callback"},
	} {
		if old.value == "" {
			continue
		}
		base, ok := strings.CutSuffix(old.value, old.path)
		if !ok || origin != "" && origin != base {
			return "", startupError{hint: old.name + " no longer has an address of its own. Set WADDLEBY_WEB_ORIGIN to the address where you open Waddleby, register " + old.path + " below it, delete the old setting and run deploy/prepare.py"}
		}
		slog.Warn("setting is no longer used, set WADDLEBY_WEB_ORIGIN instead", "setting", old.name)
		origin = base
	}
	return cmp.Or(origin, "http://127.0.0.1:8080"), nil
}

func runGateway(ctx context.Context, cfg gatewayConfig) error {
	conn := cfg.Connection
	origin, err := cfg.origin()
	if err != nil {
		return err
	}
	b, err := conn.connect("gateway")
	if err != nil {
		return err
	}
	defer b.Close()
	b.Observe(telemetry.New("gateway", os.Stderr))
	store := gateway.Worker{Bus: b}
	web := &gateway.Service{Metrics: b.Metrics, Zone: cfg.Zone, Root: settings.Root, Store: store,
		Providers: cfg.Providers, Origin: origin, ReplacePeople: store.ReplacePeople,
		Resume: store.ContinueReviews, ReviewChanged: b.Notify}
	if err := web.PrepareSetup(conn.secret); err != nil {
		return startupError{err, "cannot read the settings of connected apps; check the gateway’s volumes, and if you upgraded, the old Google, Slack and Apple settings"}
	}
	if err := web.PrepareGoogle(); err != nil {
		return err
	}
	// The worker must be serving the journal before any provider can execute.
	if err := web.RestoreReviews(ctx, store); err != nil {
		return startupError{err, "cannot restore approvals; check worker and NATS"}
	}
	if err := web.SyncPeople(ctx); err != nil {
		return err
	}
	var subscribed atomic.Int32
	ready := readiness("gateway", func(context.Context) bool { return subscribed.Load() == 2 && b.IsConnected() })
	return serve(ctx, privateAddr, ready, cfg.Profile, cfg.MetricsAddr, b.Metrics.Handler(), func(ctx context.Context) error {
		group, scope := errgroup.WithContext(ctx)
		group.Go(func() error { return web.ServeSlack(scope) })
		group.Go(func() error { return web.ServeMeetEvents(scope) })
		group.Go(func() error { return web.ServeGoogleEvents(scope) })
		group.Go(func() error { return b.ServeTriage(scope, web.Screen) })
		if cfg.Providers["homeassistant"] {
			group.Go(func() error { return web.RunHome(scope) })
		}
		if cfg.Providers["t3code"] {
			group.Go(func() error { return web.RunCoding(scope) })
		}
		if cfg.Providers["discord"] {
			group.Go(func() error { return web.RunDiscord(scope) })
		}
		if cfg.Providers["github"] || cfg.Providers["linear"] {
			group.Go(func() error { return web.ServeWorkEvents(scope) })
		}
		group.Go(func() error { return web.ServeReviewReturns(scope) })

		markReady := func() {
			if subscribed.Add(1) == 2 {
				b.Notify()
			}
		}
		group.Go(func() error { return b.ServeGateway(scope, web.Gateway, markReady) })
		group.Go(func() error { return b.ServeLane(scope, bus.Control, web.ControlHandler(), markReady) })
		return group.Wait()
	})
}
