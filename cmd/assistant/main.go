// Command assistant replays the supplier fixture without the live agent or owner credentials.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/spf13/cobra"
	"waddleby.local/waddleby/broker"
	"waddleby.local/waddleby/codex"
	"waddleby.local/waddleby/week"
)

func main() { os.Exit(run()) }

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if err := newCommand().ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func generate(ctx context.Context) ([]week.Decision, error) {
	return week.Replay(ctx, func(ctx context.Context, s string) (week.Assessment, error) {
		a, err := codex.Assess(ctx, s)
		if err != nil {
			return week.Assessment{}, err
		}
		return week.Assessment{Summary: a.Summary, Complete: a.Change != "uncertain" && a.Coverage == "complete"}, nil
	})
}

func newCommand() *cobra.Command {
	root := &cobra.Command{Use: "assistant", Short: "Replay the supplier week fixture", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(&cobra.Command{Use: "demo", Short: "Generate a supplier week without PostgreSQL", Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			rows, err := generate(c.Context())
			if err != nil {
				return err
			}
			return output(c, rows)
		},
	})
	root.AddCommand(&cobra.Command{Use: "doctor", Short: "Validate fixture storage", Args: cobra.NoArgs, RunE: database})
	root.AddCommand(&cobra.Command{Use: "activity", Short: "Print the stored supplier week", Args: cobra.NoArgs, RunE: database})
	root.AddCommand(&cobra.Command{Use: "replay", Short: "Publish and print the supplier week", Args: cobra.NoArgs, RunE: database})
	return root
}

func output(c *cobra.Command, v any) error {
	enc := json.NewEncoder(c.OutOrStdout())
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func database(c *cobra.Command, _ []string) error {
	ctx := c.Context()
	dir := os.Getenv("WADDLEBY_SECRETS_DIR")
	if dir == "" {
		dir = "/run/secrets"
	}
	secret, err := os.ReadFile(filepath.Join(dir, "broker_db"))
	if err != nil {
		return fmt.Errorf("read broker password: %w", err)
	}
	dsn := os.Getenv("WADDLEBY_DATABASE_URL")
	if dsn == "" {
		dsn = "host=postgres dbname=assistant connect_timeout=5 statement_timeout=30000"
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return errors.New("invalid fixture database settings")
	}
	cfg.User = "broker_login"
	cfg.Password = strings.TrimSpace(string(secret))
	if cfg.Password == "" {
		return errors.New("empty broker password")
	}
	db, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close(context.Background()) }()
	if c.Name() == "doctor" {
		if err := broker.Doctor(ctx, db); err != nil {
			return err
		}
		return output(c, map[string]any{"fixture": true, "database": "ready", "migration": 2})
	}
	if c.Name() == "replay" {
		if err := broker.Publish(ctx, db, generate); err != nil {
			return err
		}
	}
	rows, err := broker.Activity(ctx, db)
	if err != nil {
		return err
	}
	return output(c, rows)
}
