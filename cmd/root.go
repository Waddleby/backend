// Package cmd wires each Waddleby command to its configuration and dependencies.
package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"

	"waddleby.local/waddleby/telemetry"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/contracts"
	"waddleby.local/waddleby/migrations"
)

// Optional linker stamps. Source builds can use the Go toolchain's VCS information.
var commit, date string

func buildVersion() string {
	version, revision, built := contracts.Version, commit, date
	if info, ok := debug.ReadBuildInfo(); ok {
		if (version == "" || version == "dev") && info.Main.Version != "" && info.Main.Version != "(devel)" {
			version = info.Main.Version
		}
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				if revision == "" {
					revision = s.Value
				}
			case "vcs.time":
				if built == "" {
					built = s.Value
				}
			}
		}
	}
	if version == "" {
		version = "dev"
	}
	if detail := strings.TrimSpace(revision + " " + built); detail != "" {
		version += " (" + detail + ")"
	}
	return version
}

// NewRootCmd returns an independent command tree for one invocation.
func NewRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use: "waddleby", Short: "Run a Waddleby service", Version: buildVersion(),
		SilenceUsage: true, SilenceErrors: true,
	}
	root.PersistentFlags().String("config", "", "Optional local configuration file")
	root.PersistentFlags().String("secrets-dir", "/run/secrets", "Directory containing mounted service secrets")
	root.AddCommand(apiCmd(), gatewayCmd(), triageCmd(), workerCmd(), agentCmd(), planCmd(), evalCmd(), verifyCmd(false), verifyCmd(true), probeCmd(), migrateCmd(), browserProxyCmd())
	return root
}

// Driver and flag errors can quote credentials. Only application-owned
// hints are safe to emit in structured service logs.
type startupError struct {
	cause error
	hint  string
}

func (e startupError) Error() string {
	if e.cause != nil {
		return e.cause.Error()
	}
	return e.hint
}
func (e startupError) Unwrap() error { return e.cause }

func StartupDetail(err error) string {
	if e, ok := errors.AsType[startupError](err); ok {
		return e.hint
	}
	return "check service configuration and dependencies"
}

// A process receives only its own typed settings and cancellation signal.
func service[T any](name, description string, run func(context.Context, T) error) *cobra.Command {
	c := &cobra.Command{Use: name, Short: description}
	c.Args = func(c *cobra.Command, args []string) error {
		if err := cobra.NoArgs(c, args); err != nil {
			return startupError{err, "unexpected arguments, see waddleby " + name + " --help"}
		}
		return nil
	}
	c.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return startupError{err, "invalid flags, see waddleby " + name + " --help"}
	})
	c.Flags().String("metrics-addr", "", "Dedicated private Prometheus scrape IP and port (disabled by default)")
	c.Flags().String("pprof-addr", "", "Optional private profiler on a loopback IP and port")
	busFlag(c)
	c.RunE = func(c *cobra.Command, _ []string) error {
		telemetry.InstallLogger(name, os.Stderr)
		if err := rejectRemoved(c); err != nil {
			return err
		}
		var cfg T
		if err := load(c, &cfg); err != nil {
			return startupError{err, "check WADDLEBY_CONFIG and environment variable types"}
		}
		return run(c.Context(), cfg)
	}
	return c
}

// Bind only the selected command. An agent has no worker reservation setting,
// even when the same Compose deployment supplies both with a single slot.
func load(c *cobra.Command, dst any) error {
	v, err := configuration(c)
	if err != nil {
		return err
	}
	if err := v.Unmarshal(dst); err != nil {
		return fmt.Errorf("decode configuration: %w", err)
	}
	return nil
}

func configuration(c *cobra.Command) (*viper.Viper, error) {
	v := viper.New()
	v.SetEnvPrefix("WADDLEBY")
	v.SetEnvKeyReplacer(strings.NewReplacer("-", "_", ".", "_"))
	v.AutomaticEnv()
	if err := v.BindPFlags(c.Flags()); err != nil {
		return nil, err
	}
	if path := v.GetString("config"); path != "" {
		v.SetConfigFile(path)
		if err := v.ReadInConfig(); err != nil {
			return nil, fmt.Errorf("read configuration: %w", err)
		}
	}
	return v, nil
}

type connection struct {
	Dir  string `mapstructure:"secrets-dir"`
	NATS string `mapstructure:"nats-url"`
}

// Project keys are deployment settings. Never accept a flag or a web override.
func projectKey(variable string) (string, error) {
	key := os.Getenv(variable)
	if key == "" || strings.ContainsAny(key, " \r\n\t") {
		return "", startupError{hint: "configure " + variable + " in Compose"}
	}
	return key, nil
}

func (cfg connection) secret(name string) (string, error) {
	if cfg.Dir == "" {
		return "", startupError{hint: "empty secrets directory"}
	}
	data, err := os.ReadFile(filepath.Join(cfg.Dir, name))
	if err != nil {
		return "", startupError{fmt.Errorf("read %s: %w", name, err), "check mounted secrets and file permissions"}
	}
	value := strings.TrimSpace(string(data))
	if value == "" {
		return "", startupError{fmt.Errorf("empty %s secret", name), "empty service secret"}
	}
	return value, nil
}

func (cfg connection) connect(role string) (*bus.Bus, error) {
	if cfg.NATS == "" {
		return nil, startupError{hint: "set --nats-url or WADDLEBY_NATS_URL"}
	}
	pw, err := cfg.secret("bus_" + role)
	if err != nil {
		return nil, err
	}
	b, err := bus.Connect(cfg.NATS, role, pw)
	if err != nil {
		return nil, startupError{err, "check NATS connectivity and credentials"}
	}
	return b, nil
}

func capacityFlag(c *cobra.Command) {
	c.Flags().Int("inference-max-concurrent", 4, "Concurrent turns across conversations")
}

// Research runs beside the ordinary capacity. The worker and agent need the
// same value.
func researchFlag(c *cobra.Command) {
	c.Flags().Int("research-parallel", 3, "Concurrent researchers, in addition to ordinary turns")
}

func checkResearch(lanes int) error {
	if lanes < 1 || lanes > 16 {
		return startupError{hint: "--research-parallel must be between 1 and 16"}
	}
	return nil
}

// jobsFlag must have the same value on the worker and the agent.
func jobsFlag(c *cobra.Command) {
	c.Flags().Int("browser-jobs", 3, "Concurrent jobs in the shared browser, in addition to ordinary turns")
}

func checkJobs(jobs int) error {
	if jobs < 1 || jobs > 6 {
		return startupError{hint: "--browser-jobs must be between 1 and 6"}
	}
	return nil
}

func checkCapacity(total int) error {
	if total < 1 || total > 32 {
		return startupError{hint: "--inference-max-concurrent must be between 1 and 32"}
	}
	return nil
}

func busFlag(c *cobra.Command) {
	c.Flags().String("nats-url", "nats://nats:4222", "Internal NATS address")
}

func migrateCmd() *cobra.Command {
	c := &cobra.Command{
		Use: "migrate", Short: "Apply verified database migrations", Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if err := rejectRemoved(c); err != nil {
				return err
			}
			var cfg databaseConfig
			if err := load(c, &cfg); err != nil {
				return err
			}
			db, err := pgxpool.ParseConfig(cfg.DSN)
			if err != nil {
				return startupError{hint: "invalid PostgreSQL connection settings"}
			}
			if db.ConnConfig.Database != "assistant" {
				return errors.New("migrations require the assistant database")
			}
			return migrations.Run(c.Context(), db.ConnConfig, cfg.Connection.secret)
		},
	}
	databaseURLFlag(c)
	return c
}
