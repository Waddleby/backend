package cmd

import (
	"context"
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"

	"waddleby.local/waddleby/api"
	"waddleby.local/waddleby/browser/remote"
	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/console"
	"waddleby.local/waddleby/gateway"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/setup"
	"waddleby.local/waddleby/telemetry"
	"waddleby.local/waddleby/triage"
	"waddleby.local/waddleby/worker"
)

// quietHours apply until the owner chooses their own in the app.
const quietHours = "22:00-07:00"

type databaseConfig struct {
	Connection      connection `mapstructure:",squash"`
	DSN             string     `mapstructure:"database-url"`
	Profile         string     `mapstructure:"pprof-addr"`
	Zone            string     `mapstructure:"timezone"`
	ScheduledAI     bool       `mapstructure:"scheduled-ai"`
	ConnectorChecks bool       `mapstructure:"connector-checks"`
}

func databaseURLFlag(c *cobra.Command) {
	c.Flags().String("database-url", "host=postgres dbname=assistant connect_timeout=4 pool_max_conns=4 sslmode=disable", "PostgreSQL connection settings without credentials")
}

func browserFlag(c *cobra.Command) {
	c.Flags().String("browser-url", "", "Address of the optional browser service, with the browser_token secret")
}

func browserKey(conn connection, address string) (string, error) {
	if u, err := url.Parse(address); err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return "", startupError{hint: "browser-url needs an address such as http://browser-control:9400"}
	}
	return conn.secret("browser_token")
}

func databaseFlags(c *cobra.Command) {
	f := c.Flags()
	databaseURLFlag(c)
	f.String("timezone", "Europe/Zurich", "Schedule time zone")
	f.Bool("scheduled-ai", true, "Run scheduled AI work such as follow-ups, recurring tasks and research")
	f.Bool("connector-checks", true, "Assess changes from connected apps automatically")
}

func (cfg databaseConfig) open(ctx context.Context, login, role string) (*chat.Store, *bus.Bus, func(), error) {
	policy, err := chat.NewSchedulePolicy(cfg.Zone, quietHours, cfg.ScheduledAI, cfg.ConnectorChecks)
	if err != nil {
		return nil, nil, nil, startupError{err, "check the time zone"}
	}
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
	b.Metrics.Database(func() telemetry.PoolStats { return pool.Stat() })
	s := chat.NewStore(pool, policy, b.Notify)
	s.Metrics = b.Metrics
	if err := s.Ready(ctx); err != nil {
		closeServices()
		return nil, nil, nil, startupError{err, "check PostgreSQL schema and service login"}
	}
	follow, stop := context.WithCancel(ctx)
	var following sync.WaitGroup
	following.Go(func() { s.FollowSettings(follow) })
	return s, b, func() { stop(); following.Wait(); closeServices() }, nil
}

type apiConfig struct {
	MetricsAddr string         `mapstructure:"metrics-addr"`
	WebOrigin   string         `mapstructure:"web-origin"`
	BrowserURL  string         `mapstructure:"browser-url"`
	Team        string         `mapstructure:"apple-team"`
	OldTeam     string         `mapstructure:"apns-team"`
	KeyID       string         `mapstructure:"apns-key-id"`
	Topic       string         `mapstructure:"apns-topic"`
	Sandbox     bool           `mapstructure:"apns-sandbox"`
	Database    databaseConfig `mapstructure:",squash"`
}

func apiCmd() *cobra.Command {
	c := service("api", "Serve owner WebSocket and HTTP requests", runAPI)
	databaseFlags(c)
	c.Flags().String("web-origin", "", "Trusted HTTPS origin for optional WebAuthn sign-in")
	browserFlag(c)
	c.Flags().String("apple-team", "", "Apple developer team ID, to send push notifications")
	c.Flags().String("apns-team", "", "Former name of --apple-team")
	c.Flags().String("apns-key-id", "", "APNs signing key ID")
	c.Flags().String("apns-topic", "", "Signed Apple app bundle identifier")
	c.Flags().Bool("apns-sandbox", false, "Use development APNs")
	return c
}

func runAPI(ctx context.Context, cfg apiConfig) error {
	conn := cfg.Database.Connection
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
	if cfg.OldTeam != "" && cfg.Team != "" && cfg.Team != cfg.OldTeam {
		return startupError{hint: "WADDLEBY_APPLE_TEAM and WADDLEBY_APNS_TEAM differ. Keep the team of the push key in WADDLEBY_APPLE_TEAM and delete the other one"}
	}
	keys, err := openAPISetup(cfg, store)
	if err != nil {
		return startupError{err, "cannot read the settings for calls and notifications, check the web_access volume"}
	}
	srv := api.New(store)
	srv.Metrics = b.Metrics
	srv.EnableVoice(keys.Voice)
	if cfg.BrowserURL != "" {
		key, err := browserKey(conn, cfg.BrowserURL)
		if err != nil {
			return err
		}
		srv.EnableBrowser(cfg.BrowserURL, key)
	}
	if err := b.Attach(store.Invalidate, srv.Preview); err != nil {
		return err
	}
	defer srv.Shutdown()
	mux := http.NewServeMux()
	ready := readiness("api", func(ctx context.Context) bool {
		return b.IsConnected() && store.Ready(ctx) == nil
	})
	client := gateway.Client{Bus: b}
	web := &console.Console{Integrations: client, Plan: b.Login, SkillsDir: "/opt/waddleby/skills", Zone: cfg.Database.Zone, Root: settings.Root, Store: store, Setup: []console.SetupPart{
		{Groups: []string{"google", "slack", "apple", "screening"}, Source: client.Setup()},
		{Groups: []string{"models"}, Source: setup.Asked(b.Login)},
		{Groups: []string{"calls", "push"}, Source: keys.files},
		{Groups: []string{"screening-rules", "background"}, Source: store.Setup()},
	}}
	if err := web.OpenEnrollment(os.Stdout, cfg.WebOrigin); err != nil {
		return startupError{err, "check enrollment settings and web origin"}
	}
	if err := web.LoadDevices(); err != nil {
		return err
	}
	srv.Device = web.Device
	srv.Web = web
	if err := srv.ResumeCalls(ctx); err != nil {
		return startupError{err, "check the database"}
	}
	store.LinkedApps = client.Apps
	store.Approvals = client
	store.DiscardReview = client.Discard
	mountAPI(mux, ready, web, srv, token)
	return serve(ctx, ":8080", b.Metrics.HTTP(onlyBackend(mux)), cfg.Database.Profile, cfg.MetricsAddr, b.Metrics.Handler(), func(ctx context.Context) error { return keys.deliver(ctx, b.Metrics) })
}

type workerConfig struct {
	MetricsAddr string          `mapstructure:"metrics-addr"`
	Timing      string          `mapstructure:"update-timing"`
	Connections map[string]bool `mapstructure:"connections"`
	SelfHosted  bool            `mapstructure:"triage-self-hosted"`
	Triage      string          `mapstructure:"triage-mode"`
	Confidence  float64         `mapstructure:"triage-confidence"`
	Tokens      int             `mapstructure:"triage-monthly-tokens"`
	Database    databaseConfig  `mapstructure:",squash"`
	BrowserURL  string          `mapstructure:"browser-url"`
	Total       int             `mapstructure:"inference-max-concurrent"`
	Pictures    int             `mapstructure:"call-pictures-gb"`
	Reserved    int             `mapstructure:"interactive-reserved"`
	Research    int             `mapstructure:"research-parallel"`
	Jobs        int             `mapstructure:"browser-jobs"`
}

func workerCmd() *cobra.Command {
	c := service("worker", "Schedule work and own conversation leases", runWorker)
	databaseFlags(c)
	capacityFlag(c)
	researchFlag(c)
	browserFlag(c)
	jobsFlag(c)
	f := c.Flags()
	for _, id := range []string{"github", "linear", "notion", "homeassistant", "google"} {
		f.Bool("connections."+id, false, "Monitor the enabled "+id+" connector")
	}
	f.String("update-timing", "observe", "Learned notification threshold: observe (record only), adaptive (apply) or off")
	f.Bool("triage-self-hosted", false, "Do not apply the monthly token allowance, for a model on your own server")
	f.String("triage-mode", "local", "Routine connector screening: local, shadow or filter")
	f.Float64("triage-confidence", triage.DefaultConfidence, "How likely an event must be to need no attention before filter mode drops it, above 0 and at most 1")
	f.Int("triage-monthly-tokens", 50_000_000, "Monthly screening token allowance")
	f.Int("call-pictures-gb", 4, "Storage for pictures from video calls in GB. The oldest are deleted first")
	f.Int("interactive-reserved", 1, "Capacity reserved for owner input")
	return c
}

func runWorker(ctx context.Context, cfg workerConfig) error {
	if err := checkCapacity(cfg.Total); err != nil {
		return err
	}
	if err := checkResearch(cfg.Research); err != nil {
		return err
	}
	if err := checkJobs(cfg.Jobs); err != nil {
		return err
	}
	if cfg.Reserved < 0 || cfg.Reserved >= cfg.Total {
		return startupError{hint: "--interactive-reserved must be nonnegative and fewer than the total slots"}
	}
	if cfg.Confidence <= 0 || cfg.Confidence > 1 {
		return startupError{hint: "--triage-confidence must be above 0 and at most 1"}
	}
	if cfg.Pictures < 1 || cfg.Pictures > 1<<20 {
		return startupError{hint: "--call-pictures-gb must be at least 1"}
	}
	store, b, closeServices, err := cfg.Database.open(ctx, "runtime", "worker")
	if err != nil {
		return err
	}
	defer closeServices()
	store.SetPictureLimit(int64(cfg.Pictures) * 1e9)
	store.Gateway = b.Gateway
	store.SetResearchLanes(cfg.Research)
	if err := store.ConfigureConnections(ctx, cfg.Connections); err != nil {
		return err
	}
	if err := store.ConfigureTriage(chat.TriageConfig{Timing: cfg.Timing, SelfHosted: cfg.SelfHosted, Mode: cfg.Triage, Confidence: cfg.Confidence, MonthlyTokens: cfg.Tokens, Decide: b.Decide}); err != nil {
		return startupError{err, "check worker triage settings"}
	}
	if err := store.TakeOptions(ctx); err != nil {
		return startupError{err, "check the background settings and the database"}
	}
	var shared chat.Browser
	if cfg.BrowserURL != "" {
		key, err := browserKey(cfg.Database.Connection, cfg.BrowserURL)
		if err != nil {
			return err
		}
		shared = remote.New(cfg.BrowserURL, key)
	}
	if err := b.Prepare(ctx); err != nil {
		return err
	}
	if err := b.Attach(store.Invalidate, nil); err != nil {
		return err
	}
	var subscribed atomic.Bool
	ready := readiness("worker", func(ctx context.Context) bool { return subscribed.Load() && b.IsConnected() && store.Ready(ctx) == nil })
	capacity := worker.Capacity{Total: cfg.Total, Reserved: cfg.Reserved}
	return serve(ctx, privateAddr, ready, cfg.Database.Profile, cfg.MetricsAddr, b.Metrics.Handler(), func(ctx context.Context) error {
		group, ctx := errgroup.WithContext(ctx)
		recoverResults, err := store.Recovery(ctx, b.Result)
		if err != nil {
			return err
		}
		group.Go(recoverResults)
		group.Go(func() error { return store.Triage(ctx) })
		group.Go(func() error {
			return b.ServeLane(ctx, bus.State, gateway.StateHandler(store), func() { subscribed.Store(true) })
		})
		group.Go(func() error { return store.PollGateway(ctx) })
		group.Go(func() error {
			store.RunBrowser(ctx, shared, cfg.Jobs, b.Turn)
			return nil
		})
		group.Go(func() error { return worker.Run(ctx, store, capacity, b.Turn, b.Preview, b.IsConnected) })
		return group.Wait()
	})
}
