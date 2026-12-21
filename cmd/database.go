package cmd

import (
	"context"
	"encoding/hex"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"

	"waddleby.local/waddleby/api"
	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/console"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/push"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/telemetry"
	"waddleby.local/waddleby/worker"
)

type databaseConfig struct {
	Connection      connection `mapstructure:",squash"`
	DSN             string     `mapstructure:"database-url"`
	Profile         string     `mapstructure:"pprof-addr"`
	Zone            string     `mapstructure:"timezone"`
	Quiet           string     `mapstructure:"quiet-hours"`
	Updates         int        `mapstructure:"daily-updates"`
	Budget          int        `mapstructure:"daily-ai-runs"`
	ConnectorBudget int        `mapstructure:"daily-connector-runs"`
}

func databaseURLFlag(c *cobra.Command) {
	c.Flags().String("database-url", "host=postgres dbname=assistant connect_timeout=4 pool_max_conns=4 sslmode=disable", "PostgreSQL connection settings without credentials")
}

func databaseFlags(c *cobra.Command) {
	f := c.Flags()
	databaseURLFlag(c)
	f.String("timezone", "Europe/Zurich", "Schedule time zone")
	f.String("quiet-hours", "22:00-07:00", "Local background quiet hours")
	f.Int("daily-updates", 3, "Discretionary updates per local day")
	f.Int("daily-ai-runs", 8, "Scheduled AI checks per local day")
	f.Int("daily-connector-runs", -1, "Connector wakes (-1 unlimited, 0 disabled, positive legacy settings enable unlimited wakes)")
}

func (cfg databaseConfig) open(ctx context.Context, login, role string) (*chat.Store, *bus.Bus, func(), error) {
	policy, err := chat.NewSchedulePolicy(cfg.Zone, cfg.Quiet, cfg.Budget, cfg.ConnectorBudget)
	if err != nil {
		return nil, nil, nil, startupError{err, "check time zone, quiet hours and daily budgets"}
	}
	if cfg.Updates < 0 || cfg.Updates > 1000 {
		return nil, nil, nil, startupError{hint: "invalid WADDLEBY_DAILY_UPDATES"}
	}
	policy.DailyUpdates = cfg.Updates
	db, err := pgxpool.ParseConfig(cfg.DSN)
	if err != nil {
		return nil, nil, nil, startupError{hint: "invalid PostgreSQL connection settings"}
	}
	db.ConnConfig.User = login + "_login"
	db.ConnConfig.Password, err = cfg.Connection.secret(login + "_db")
	if err != nil {
		return nil, nil, nil, err
	}
	// Validate the local settings before contacting either dependency.
	b, err := cfg.Connection.connect(role)
	if err != nil {
		return nil, nil, nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, db)
	if err != nil {
		b.Close()
		return nil, nil, nil, err
	}
	closeServices := func() { pool.Close(); b.Close() }
	b.Observe(telemetry.New(role, os.Stderr))
	b.Metrics.Database(pool)
	s := chat.NewStore(pool, policy, b.Notify)
	s.Metrics = b.Metrics
	if err := s.Ready(ctx); err != nil {
		closeServices()
		return nil, nil, nil, startupError{err, "check PostgreSQL schema and service login"}
	}
	return s, b, closeServices, nil
}

type apiConfig struct {
	MetricsAddr            string          `mapstructure:"metrics-addr"`
	WebOrigin              string          `mapstructure:"web-origin"`
	Providers              map[string]bool `mapstructure:"connections"`
	MCP                    string          `mapstructure:"mcp-servers"`
	Web                    bool            `mapstructure:"web"`
	MeetEventsTopic        string          `mapstructure:"meet-events-topic"`
	MeetEventsSubscription string          `mapstructure:"meet-events-subscription"`
	GoogleRedirect         string          `mapstructure:"google-redirect-uri"`
	LiveVoice              bool            `mapstructure:"live-voice"`
	Team                   string          `mapstructure:"apns-team"`
	KeyID                  string          `mapstructure:"apns-key-id"`
	Topic                  string          `mapstructure:"apns-topic"`
	Sandbox                bool            `mapstructure:"apns-sandbox"`
	Database               databaseConfig  `mapstructure:",squash"`
}

func apiCmd() *cobra.Command {
	c := service("api", "Serve owner WebSocket and HTTP requests", runAPI)
	databaseFlags(c)
	c.Flags().String("mcp-servers", "[]", "Deployment MCP servers")
	c.Flags().String("web-origin", "", "Trusted HTTPS origin for optional WebAuthn sign-in")
	c.Flags().Bool("web", false, "Serve the owner setup console")
	for _, id := range []string{"github", "linear", "notion", "homeassistant", "slack"} {
		c.Flags().Bool("connections."+id, false, "Offer the official "+id+" MCP server")
	}
	c.Flags().Bool("connections.discord", false, "Offer the unofficial Discord connector in web settings (personal account risk)")
	c.Flags().String("meet-events-topic", "", "Full Pub/Sub topic name for Meet transcript events")
	c.Flags().String("meet-events-subscription", "", "Full pull subscription name for Meet transcript events")
	c.Flags().String("google-redirect-uri", "", "Registered Google web redirect URI")
	c.Flags().Bool("live-voice", false, "Enable GPT-Live calls with the WADDLEBY_LIVE_VOICE_API_KEY environment variable")
	c.Flags().String("apns-team", "", "APNs team ID")
	c.Flags().String("apns-key-id", "", "APNs signing key ID")
	c.Flags().String("apns-topic", "", "Signed Apple app bundle identifier")
	c.Flags().Bool("apns-sandbox", false, "Use development APNs")
	return c
}

func runAPI(ctx context.Context, cfg apiConfig) error {
	conn := cfg.Database.Connection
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
	token, err := conn.secret("chat_token")
	if err != nil {
		return err
	}
	if _, err := hex.DecodeString(token); err != nil || len(token) != 64 {
		return startupError{hint: "invalid owner token"}
	}
	store, b, closeServices, err := cfg.Database.open(ctx, "chat", "api")
	if err != nil {
		return err
	}
	defer closeServices()
	var deliver func(context.Context) error
	if cfg.Topic != "" || cfg.Team != "" || cfg.KeyID != "" {
		key, err := conn.secret("apns_key")
		if err != nil {
			return err
		}
		client, err := push.New(cfg.Team, cfg.KeyID, cfg.Topic, key, cfg.Sandbox)
		if err != nil {
			return startupError{err, "check APNs configuration"}
		}
		store.EnablePush()
		deliver = func(ctx context.Context) error {
			return store.DeliverPush(ctx, func(ctx context.Context, alert push.Alert) push.Outcome {
				call := b.Metrics.Begin("push")
				result := client.Send(ctx, alert)
				call.End(map[push.Outcome]string{push.Sent: "accepted", push.Unregistered: "unregistered", push.Retry: "retry", push.Rejected: "rejected"}[result])
				return result
			})
		}
	}
	srv := api.New(store)
	srv.Metrics = b.Metrics
	if cfg.LiveVoice {
		key, err := projectKey("WADDLEBY_LIVE_VOICE_API_KEY")
		if err != nil {
			return err
		}
		srv.EnableVoice(func() string { return key })
	}
	if err := b.Attach(store.Invalidate, srv.Preview); err != nil {
		return err
	}
	defer srv.Shutdown()
	mux := http.NewServeMux()
	mux.Handle("GET /readyz", readiness("api", func(ctx context.Context) bool {
		return b.IsConnected() && store.Ready(ctx) == nil
	}))
	if cfg.Web {
		web := &console.Console{Metrics: b.Metrics, Zone: cfg.Database.Zone, Root: settings.Root, Store: store}
		if err := web.OpenEnrollment(os.Stdout, cfg.WebOrigin); err != nil {
			return startupError{err, "check enrollment settings and web origin"}
		}
		web.Providers = cfg.Providers
		if cfg.Providers["slack"] {
			if err := web.ConfigureSlack(os.Getenv("WADDLEBY_SLACK_CLIENT_ID"), os.Getenv("WADDLEBY_SLACK_CLIENT_SECRET"), os.Getenv("WADDLEBY_SLACK_APP_TOKEN"), os.Getenv("WADDLEBY_SLACK_REDIRECT_URI")); err != nil {
				return startupError{err, "check Slack credentials and redirect URI"}
			}
		}
		web.Plan = b.Login
		if cfg.GoogleRedirect != "" {
			raw, err := conn.secret("google_oauth")
			if err != nil {
				return err
			}
			web.Google, err = console.GoogleExport(raw, cfg.GoogleRedirect)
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
		if err := web.LoadDevices(); err != nil {
			return err
		}
		srv.Device = web.Device
		srv.WebSession = web.WebSession
		store.LinkedApps = web.LinkedApps
		store.Approvals = web.ApprovalSummaries
		store.DiscardReview = web.DiscardPendingReview
		web.ReviewChanged = store.Invalidate
		if err := web.RestoreReviews(ctx, store); err != nil {
			return err
		}
		web.Resume = store.ContinueReviews
		web.ReplacePeople = store.ReplacePeople
		store.Gateway = web.Gateway
		if err := web.PrepareGoogle(); err != nil {
			return err
		}
		web.SkillsDir = "/opt/waddleby/skills"
		web.Servers = servers
		web.Tokens = tokens
		if err := web.SyncPeople(ctx); err != nil {
			return err
		}
		web.Mount(mux)
		pushLoop := deliver
		deliver = func(ctx context.Context) error {
			group, scope := errgroup.WithContext(ctx)
			if pushLoop != nil {
				group.Go(func() error { return pushLoop(scope) })
			}
			if cfg.Providers["slack"] {
				group.Go(func() error { return web.ServeSlack(scope) })
			}
			if cfg.Providers["discord"] {
				group.Go(func() error { return web.RunDiscord(scope) })
			}
			if cfg.MeetEventsTopic != "" {
				group.Go(func() error { return web.ServeMeetEvents(scope) })
			}
			group.Go(func() error { return web.ServeReviewReturns(scope) })
			group.Go(func() error { return b.ServeGateway(scope, web.Gateway) })
			return group.Wait()
		}
	}
	mux.Handle("/", srv.Handler(token))
	return serve(ctx, ":8080", b.Metrics.HTTP(mux), cfg.Database.Profile, cfg.MetricsAddr, b.Metrics.Handler(), deliver)
}

type workerConfig struct {
	MetricsAddr    string          `mapstructure:"metrics-addr"`
	Patterns       string          `mapstructure:"wake-patterns"`
	Connections    map[string]bool `mapstructure:"connections"`
	Investigations string          `mapstructure:"investigation-mode"`
	Bookings       string          `mapstructure:"booking-mode"`
	Adaptive       bool            `mapstructure:"adaptive-routing"`
	SelfHosted     bool            `mapstructure:"triage-self-hosted"`
	Triage         string          `mapstructure:"triage-mode"`
	Window         time.Duration   `mapstructure:"triage-window"`
	Tokens         int             `mapstructure:"triage-monthly-tokens"`
	Database       databaseConfig  `mapstructure:",squash"`
	Total          int             `mapstructure:"inference-max-concurrent"`
	Reserved       int             `mapstructure:"interactive-reserved"`
	Fast           string          `mapstructure:"fast-model"`
	Deep           string          `mapstructure:"deep-model"`
}

func workerCmd() *cobra.Command {
	c := service("worker", "Schedule work and own conversation leases", runWorker)
	databaseFlags(c)
	capacityFlag(c)
	f := c.Flags()
	for _, id := range []string{"github", "linear", "notion", "homeassistant", "google"} {
		f.Bool("connections."+id, false, "Monitor the enabled "+id+" connector")
	}
	f.String("wake-patterns", "adaptive", "Local Home Assistant patterns: adaptive, observe or off")
	f.String("investigation-mode", "sources", "Read-only investigations: off, sources, or history (also search recent Main Chat owner messages)")
	f.String("booking-mode", "shadow", "Match Google booking references locally (off, shadow or active)")
	f.Bool("adaptive-routing", false, "Keep single and protected event groups together for agent review")
	f.Bool("triage-self-hosted", false, "Use an unmetered local decision model")
	f.String("triage-mode", "local", "Routine connector screening: local, shadow or filter")
	f.Duration("triage-window", 2*time.Minute, "Maximum wait for routine connector batches")
	f.Int("triage-monthly-tokens", 50_000_000, "Monthly Decisions input token allowance")
	f.Int("interactive-reserved", 1, "Capacity reserved for owner input")
	modelGroupFlags(c)
	return c
}

func runWorker(ctx context.Context, cfg workerConfig) error {
	if err := checkCapacity(cfg.Total); err != nil {
		return err
	}
	if cfg.Reserved < 0 || cfg.Reserved >= cfg.Total {
		return startupError{hint: "--interactive-reserved must be nonnegative and fewer than the total slots"}
	}
	store, b, closeServices, err := cfg.Database.open(ctx, "runtime", "worker")
	if err != nil {
		return err
	}
	defer closeServices()
	store.Gateway = b.Gateway
	if err := store.ConfigureConnections(ctx, cfg.Connections); err != nil {
		return err
	}
	if err := store.ConfigureBookings(cfg.Bookings); err != nil {
		return err
	}
	if err := store.ConfigureTriage(chat.TriageConfig{Adaptive: cfg.Adaptive, Patterns: cfg.Patterns, Investigations: cfg.Investigations, SelfHosted: cfg.SelfHosted, Mode: cfg.Triage, Window: cfg.Window, MonthlyTokens: cfg.Tokens, Decide: b.Decide}); err != nil {
		return startupError{err, "check worker triage settings"}
	}
	if err := b.Prepare(ctx); err != nil {
		return err
	}
	if err := b.Attach(store.Invalidate, nil); err != nil {
		return err
	}
	var subscribed atomic.Bool
	ready := readiness("worker", func(ctx context.Context) bool { return subscribed.Load() && b.IsConnected() && store.Ready(ctx) == nil })
	capacity := worker.Capacity{Total: cfg.Total, Reserved: cfg.Reserved, FastModel: cfg.Fast, DeepModel: cfg.Deep}
	return serve(ctx, privateAddr, ready, cfg.Database.Profile, cfg.MetricsAddr, b.Metrics.Handler(), func(ctx context.Context) error {
		group, ctx := errgroup.WithContext(ctx)
		recoverResults, err := store.Recovery(ctx, b.Result)
		if err != nil {
			return err
		}
		group.Go(recoverResults)
		group.Go(func() error { return store.Triage(ctx) })
		subscribed.Store(true)
		group.Go(func() error { return store.PollGateway(ctx) })
		group.Go(func() error { return worker.Run(ctx, store, capacity, b.Turn, b.Preview, b.IsConnected) })
		return group.Wait()
	})
}

func modelGroupFlags(c *cobra.Command) {
	c.Flags().String("fast-model", "", "Override the account model for Pip, Robin, Wren and Owl")
	c.Flags().String("deep-model", "", "Override the account model for Kite investigations and Lark briefs")
}
