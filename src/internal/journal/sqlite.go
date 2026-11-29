// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

type sqliteDialect struct{}

func (sqliteDialect) Name() string { return "sqlite" }

func (sqliteDialect) Rebind(query string) string { return query }

func (sqliteDialect) Initialize(ctx context.Context, db *sql.DB) error {
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("read execution schema version: %w", err)
	}
	if version > 1 {
		return fmt.Errorf("execution schema version %d is newer than supported version 1", version)
	}
	if version == 1 {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin execution schema migration: %w", err)
	}
	defer tx.Rollback()
	statements := append(schemaStatements(false), "PRAGMA user_version = 1")
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("migrate execution schema: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit execution schema migration: %w", err)
	}
	return nil
}

func openSQLite(cfg Config) (*sql.DB, Dialect, error) {
	if cfg.StateDir == "" {
		return nil, nil, errors.New("state directory is required")
	}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("create state directory: %w", err)
	}
	path := filepath.Join(cfg.StateDir, "dbb.db")
	u := url.URL{Scheme: "file", Path: path}
	query := u.Query()
	query.Add("_pragma", "busy_timeout(5000)")
	if cfg.ReadOnly {
		query.Set("mode", "ro")
	} else {
		query.Add("_pragma", "journal_mode(WAL)")
		query.Add("_pragma", "synchronous(FULL)")
		query.Add("_pragma", "foreign_keys(ON)")
	}
	u.RawQuery = query.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, nil, fmt.Errorf("open execution database: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, nil, fmt.Errorf("connect execution database: %w", err)
	}
	if !cfg.ReadOnly {
		if err := os.Chmod(path, 0o600); err != nil {
			db.Close()
			return nil, nil, fmt.Errorf("secure execution database: %w", err)
		}
	}
	return db, sqliteDialect{}, nil
}

func schemaStatements(postgres bool) []string {
	identity := "INTEGER PRIMARY KEY AUTOINCREMENT"
	if postgres {
		identity = "BIGSERIAL PRIMARY KEY"
	}
	return []string{
		`CREATE TABLE runs (
			id TEXT PRIMARY KEY,
			job_name TEXT NOT NULL,
			job_revision TEXT NOT NULL DEFAULT '',
			trigger_name TEXT NOT NULL,
			engine TEXT NOT NULL,
			status TEXT NOT NULL CHECK (status IN ('queued', 'running', 'succeeded', 'failed', 'skipped', 'cancelled', 'timed_out', 'interrupted')),
			attempt INTEGER NOT NULL DEFAULT 1,
			queued_at_ns BIGINT NOT NULL,
			started_at_ns BIGINT,
			finished_at_ns BIGINT,
			error_category TEXT NOT NULL DEFAULT '',
			error_message TEXT NOT NULL DEFAULT '',
			metrics_json TEXT NOT NULL DEFAULT '{}',
			tool_version TEXT NOT NULL DEFAULT '',
			tool_commit TEXT NOT NULL DEFAULT '',
			tool_build_date TEXT NOT NULL DEFAULT '',
			tool_edition TEXT NOT NULL DEFAULT '',
			execution_mode TEXT NOT NULL DEFAULT '',
			environment TEXT NOT NULL DEFAULT '',
			hostname TEXT NOT NULL DEFAULT '',
			created_at_ns BIGINT NOT NULL,
			updated_at_ns BIGINT NOT NULL
		)`,
		`CREATE INDEX runs_job_queued_idx ON runs (job_name, queued_at_ns DESC)`,
		`CREATE INDEX runs_status_idx ON runs (status, queued_at_ns DESC)`,
		fmt.Sprintf(`CREATE TABLE run_events (
			id %s,
			run_id TEXT NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
			sequence INTEGER NOT NULL,
			type TEXT NOT NULL,
			actor TEXT NOT NULL DEFAULT '',
			occurred_at_ns BIGINT NOT NULL,
			payload_json TEXT NOT NULL DEFAULT '{}',
			UNIQUE (run_id, sequence)
		)`, identity),
		fmt.Sprintf(`CREATE TABLE tool_events (
			id %s,
			type TEXT NOT NULL,
			occurred_at_ns BIGINT NOT NULL,
			tool_version TEXT NOT NULL DEFAULT '',
			tool_commit TEXT NOT NULL DEFAULT '',
			tool_build_date TEXT NOT NULL DEFAULT '',
			tool_edition TEXT NOT NULL DEFAULT '',
			previous_version TEXT NOT NULL DEFAULT '',
			execution_mode TEXT NOT NULL DEFAULT '',
			environment TEXT NOT NULL DEFAULT '',
			hostname TEXT NOT NULL DEFAULT '',
			payload_json TEXT NOT NULL DEFAULT '{}'
		)`, identity),
		`CREATE INDEX tool_events_type_time_idx ON tool_events (type, occurred_at_ns DESC)`,
	}
}
