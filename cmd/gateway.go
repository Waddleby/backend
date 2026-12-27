package cmd

import (
	"context"
	"os"
	"sync/atomic"

	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"
	"waddleby.local/waddleby/applekey"
	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/connector/daily"
	"waddleby.local/waddleby/gateway"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/telemetry"
)

type gatewayConfig struct {
	Connection             connection      `mapstructure:",squash"`
	Profile                string          `mapstructure:"pprof-addr"`
	MetricsAddr            string          `mapstructure:"metrics-addr"`
	Zone                   string          `mapstructure:"timezone"`
	Providers              map[string]bool `mapstructure:"connections"`
	MCP                    string          `mapstructure:"mcp-servers"`
	MeetEventsTopic        string          `mapstructure:"meet-events-topic"`
	MeetEventsSubscription string          `mapstructure:"meet-events-subscription"`
	GoogleRedirect         string          `mapstructure:"google-redirect-uri"`
	AppleTeam              string          `mapstructure:"apple-team"`
	AppleKeyID             string          `mapstructure:"apple-key-id"`
	AppleWeather           string          `mapstructure:"apple-weather-service"`
}

func gatewayCmd() *cobra.Command {
	c := service("gateway", "Run connector policy, provider sessions and MCP tools", runGateway)
	c.Flags().String("timezone", "Europe/Zurich", "Time zone for connector previews")
	c.Flags().String("mcp-servers", "[]", "Deployment MCP servers")
	for _, id := range []string{"github", "linear", "notion", "homeassistant", "slack"} {
		c.Flags().Bool("connections."+id, false, "Offer the official "+id+" MCP server")
	}
	c.Flags().Bool("connections.t3code", false, "Offer T3 Code, to follow coding threads in web settings")
	c.Flags().Bool("connections.discord", false, "Offer the unofficial Discord connector in web settings (personal account risk)")
	c.Flags().String("meet-events-topic", "", "Full Pub/Sub topic name for Gmail and Meet transcript events")
	c.Flags().String("meet-events-subscription", "", "Full pull subscription name for Gmail and Meet transcript events")
	c.Flags().String("google-redirect-uri", "", "Registered Google web redirect URI")
	c.Flags().String("apple-team", "", "Apple developer team ID, to use Apple Weather and Apple Maps")
	c.Flags().String("apple-key-id", "", "ID of the Apple key for WeatherKit and Maps")
	c.Flags().String("apple-weather-service", "", "WeatherKit service ID")

	return c
}
func runGateway(ctx context.Context, cfg gatewayConfig) error {
	conn := cfg.Connection
	servers, err := mcpclient.Parse(cfg.MCP)
	if err != nil {
		return startupError{err, "invalid MCP server configuration"}
	}
	tokens := make(map[string]string)
	for _, s := range servers {
		if s.Bearer {
			tokens[s.Name], err = conn.secret("mcp_" + s.Name)
			if err != nil {
				return err
			}
		}
	}

	b, err := conn.connect("gateway")
	if err != nil {
		return err
	}
	defer b.Close()
	b.Observe(telemetry.New("gateway", os.Stderr))
	store := gateway.Worker{Bus: b}
	web := &gateway.Service{Metrics: b.Metrics, Zone: cfg.Zone, Root: settings.Root, Store: store,
		Providers: cfg.Providers, Servers: servers, Tokens: tokens, ReplacePeople: store.ReplacePeople,
		Resume: store.ContinueReviews, ReviewChanged: b.Notify}
	if cfg.Providers["slack"] {
		if err := web.ConfigureSlack(os.Getenv("WADDLEBY_SLACK_CLIENT_ID"), os.Getenv("WADDLEBY_SLACK_CLIENT_SECRET"), os.Getenv("WADDLEBY_SLACK_APP_TOKEN"), os.Getenv("WADDLEBY_SLACK_REDIRECT_URI")); err != nil {
			return startupError{err, "check Slack credentials and redirect URI"}
		}
	}

	if cfg.AppleTeam != "" || cfg.AppleKeyID != "" || cfg.AppleWeather != "" {
		file, err := conn.secret("apple_maps_key")
		if err != nil {
			return err
		}
		key, err := applekey.Parse(cfg.AppleTeam, cfg.AppleKeyID, file)
		if err != nil || cfg.AppleWeather == "" {
			return startupError{err, "set the Apple team, key ID and weather service together with the apple_maps_key secret"}
		}
		web.Apple = &daily.Apple{Key: key, Service: cfg.AppleWeather}
	}
	if cfg.GoogleRedirect != "" {
		raw, err := conn.secret("google_oauth")
		if err != nil {
			return err
		}
		web.Google, err = gateway.GoogleExport(raw, cfg.GoogleRedirect)
		if err != nil {
			return startupError{err, "check Google OAuth credentials and redirect URI"}
		}
	}
	if cfg.MeetEventsTopic != "" || cfg.MeetEventsSubscription != "" {
		key, err := conn.secret("google_pubsub")
		if err != nil {
			return err
		}
		if err = web.ConfigureMeetEvents(cfg.MeetEventsTopic, cfg.MeetEventsSubscription, key); err != nil {
			return startupError{err, "check Google Meet event settings and Pub/Sub credentials"}
		}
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
		if cfg.Providers["slack"] {
			group.Go(func() error { return web.ServeSlack(scope) })
		}
		if cfg.Providers["homeassistant"] {
			group.Go(func() error { return web.RunHome(scope) })
		}
		if cfg.Providers["t3code"] {
			group.Go(func() error { return web.RunCoding(scope) })
		}
		if cfg.Providers["discord"] {
			group.Go(func() error { return web.RunDiscord(scope) })
		}
		if cfg.MeetEventsTopic != "" {
			group.Go(func() error { return web.ServeMeetEvents(scope) })
		}
		if web.Google != nil {
			group.Go(func() error { return web.ServeGoogleEvents(scope) })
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
