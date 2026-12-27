// Package migrations applies the SQL embedded in the same binary as the API.
package migrations

import (
	"context"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/content"
)

//go:embed *.sql SHA256SUMS
var files embed.FS

type migration struct {
	name, sql, checksum string
}

var scripts, manifestErr = load(files)

// Version is the expected schema version, or zero for an invalid build.
var Version = len(scripts)

// Require the exact ordered manifest, including every file once and no gaps.
func load(source fs.FS) ([]migration, error) {
	names, err := fs.Glob(source, "*.sql")
	if err != nil {
		return nil, err
	}
	manifest, err := fs.ReadFile(source, "SHA256SUMS")
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, errors.New("empty migration set")
	}
	var out []migration
	var sums strings.Builder
	for i, name := range names {
		if name != fmt.Sprintf("%03d.sql", i+1) {
			return nil, fmt.Errorf("expected migration %03d.sql, found %s", i+1, name)
		}
		raw, err := fs.ReadFile(source, name)
		if err != nil {
			return nil, err
		}
		sum := fmt.Sprintf("%x", sha256.Sum256(raw))
		fmt.Fprintf(&sums, "%s  %s\n", sum, name)
		out = append(out, migration{name, string(raw), sum})
	}
	if sums.String() != string(manifest) {
		return nil, errors.New("embedded migrations disagree with SHA256SUMS")
	}
	return out, nil
}

type applied struct {
	version  int
	checksum *string
}

func verify(history []applied) error {
	if len(history) == 0 {
		return errors.New("missing or inconsistent migration 001.sql")
	}
	for i, row := range history {
		if row.version > Version {
			return fmt.Errorf("schema version %d is newer than this binary supports (%d). Use a matching binary or restore the pre-upgrade backup", row.version, Version)
		}
		if row.version != i+1 {
			return fmt.Errorf("missing or inconsistent migration %03d.sql (found version %d)", i+1, row.version)
		}
		// 001 predates the runner and commits its own NULL version row.
		if i == 0 && len(history) == 1 && row.checksum == nil {
			continue
		}
		if row.checksum == nil || *row.checksum != scripts[i].checksum {
			return fmt.Errorf("missing or inconsistent migration %s", scripts[i].name)
		}
	}
	return nil
}

// Run holds a dedicated connection for the whole migration. Closing it
// releases the session advisory lock, even after cancellation or rollback.
func Run(ctx context.Context, settings *pgx.ConnConfig, secret func(string) (string, error)) error {
	if manifestErr != nil {
		return manifestErr
	}
	cfg := settings.Copy()
	cfg.User = "postgres"
	cfg.RuntimeParams["statement_timeout"] = "120s"
	var err error
	cfg.Password, err = secret("admin")
	if err != nil {
		return err
	}
	db, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("connect for migration: %w", err)
	}
	defer func() { _ = db.Close(context.Background()) }()
	if _, err = db.Exec(ctx, "SELECT pg_advisory_lock(811921)"); err != nil {
		return err
	}
	if _, err = db.Exec(ctx, "SET lock_timeout = '15s'"); err != nil {
		return err
	}
	var fresh bool
	if err = db.QueryRow(ctx, "SELECT to_regclass('assistant.schema_versions') IS NULL").Scan(&fresh); err != nil {
		return err
	}
	if fresh {
		if _, err = db.Exec(ctx, scripts[0].sql); err != nil {
			return fmt.Errorf("bootstrap 001.sql: %w", err)
		}
	}
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "SELECT version, checksum FROM assistant.schema_versions ORDER BY version")
		if err != nil {
			return err
		}
		history, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (applied, error) {
			var a applied
			err := r.Scan(&a.version, &a.checksum)
			return a, err
		})
		if err != nil {
			return err
		}
		if err := verify(history); err != nil {
			return err
		}
		if history[0].checksum == nil {
			if _, err := tx.Exec(ctx, "UPDATE assistant.schema_versions SET checksum=$1 WHERE version=1", scripts[0].checksum); err != nil {
				return err
			}
		}
		for i := len(history); i < len(scripts); i++ {
			m := scripts[i]
			if m.name == "101.sql" {
				if err := exportContent(ctx, tx); err != nil {
					return fmt.Errorf("export owner files: %w", err)
				}
			}
			if _, err := tx.Exec(ctx, m.sql); err != nil {
				return fmt.Errorf("apply %s: %w", m.name, err)
			}
			if m.name == "167.sql" {
				if err := convertPanels(ctx, tx); err != nil {
					return fmt.Errorf("convert cards: %w", err)
				}
			}
			if _, err := tx.Exec(ctx, "INSERT INTO assistant.schema_versions(version,checksum) VALUES($1,$2)", i+1, m.checksum); err != nil {
				return err
			}
		}
		if err := content.Verify(ctx, tx); err != nil {
			return fmt.Errorf("verify owner files: %w", err)
		}
		return provision(ctx, tx, secret)
	})
}

func provision(ctx context.Context, tx pgx.Tx, secret func(string) (string, error)) error {
	if _, err := tx.Exec(ctx, "SET LOCAL log_statement='none'; SET LOCAL log_min_error_statement='panic'"); err != nil {
		return err
	}
	// Only create a login when it is missing. A restore keeps its existing
	// password. The server quotes identifiers and literals independently.
	for _, role := range []struct{ name, group string }{
		{"chat", "assistant_chat"}, {"runtime", "assistant_chat"},
		{"broker", "assistant_broker"}, {"dump", "pg_read_all_data"},
	} {
		password, err := secret(role.name + "_db")
		if err != nil {
			return err
		}
		var stmt string
		err = tx.QueryRow(ctx, `SELECT format('CREATE ROLE %I LOGIN PASSWORD %L IN ROLE %I', $1::text, $2::text, $3::text)
				WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname=$1::text)`, role.name+"_login", password, role.group).Scan(&stmt)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("prepare %s login: %w", role.name, err)
		}
		if _, err = tx.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("create %s login failed", role.name)
		}
	}
	_, err := tx.Exec(ctx, `
		ALTER ROLE runtime_login CONNECTION LIMIT 6;
		ALTER ROLE runtime_login SET statement_timeout = '8s';
		ALTER ROLE chat_login CONNECTION LIMIT 5;
		ALTER ROLE chat_login SET statement_timeout = '8s';
		ALTER ROLE broker_login CONNECTION LIMIT 14;
		ALTER ROLE broker_login SET statement_timeout = '30s';
		ALTER ROLE dump_login CONNECTION LIMIT 2;
		ALTER ROLE dump_login SET statement_timeout = '30min';
		REVOKE ALL ON DATABASE assistant FROM PUBLIC;
		GRANT CONNECT ON DATABASE assistant TO runtime_login,chat_login,broker_login,dump_login;
		ALTER DATABASE assistant SET search_path TO assistant,public;`)
	return err
}
