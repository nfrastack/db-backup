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
	"strings"

	"github.com/nfrastack/db-backup/internal/log"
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
	if version > 4 {
		return fmt.Errorf("execution schema version %d is newer than supported version 4", version)
	}
	if version == 1 {
		return nil
	}
	log.Debug("journal", "migrating execution schema", "from_version", version, "to_version", 1)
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
	log.Debug("journal", "execution schema migrated", "to_version", 1)
	return nil
}

func ensureRunTaskColumns(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, `ALTER TABLE run_tasks ADD COLUMN phase TEXT NOT NULL DEFAULT 'phase'`); err != nil {
		if !strings.Contains(err.Error(), "duplicate column name") {
			return fmt.Errorf("add run_tasks phase column: %w", err)
		}
	}
	var stale int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('run_tasks') WHERE name = 'kind'`).Scan(&stale); err == nil && stale > 0 {
		if _, err := db.ExecContext(ctx, `UPDATE run_tasks SET phase = kind WHERE phase = 'phase' AND kind IS NOT NULL AND kind != 'phase'`); err != nil {
			log.Warn("journal", "run_tasks phase backfill failed", "error", err.Error())
		}
	}
	return nil
}

func ensureInstanceColumns(ctx context.Context, db *sql.DB) error {
	added := 0
	for _, statement := range []string{
		`ALTER TABLE runs ADD COLUMN instance_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE run_events ADD COLUMN instance_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE tool_events ADD COLUMN instance_id TEXT NOT NULL DEFAULT ''`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			if strings.Contains(err.Error(), "duplicate column name") {
				continue
			}
			return fmt.Errorf("add instance_id column: %w", err)
		}
		added++
	}
	if added > 0 {
		log.Debug("journal", "instance columns ensured", "added", added)
	} else {
		log.Trace("journal", "instance columns already present")
	}
	return nil
}

func tempDir() string {
	return firstWritableDir([]string{os.Getenv("SQLITE_TMPDIR"), os.Getenv("TMPDIR"), os.TempDir(), "/var/tmp", "/usr/tmp", "/tmp", "."})
}

func firstWritableDir(candidates []string) string {
	for _, dir := range candidates {
		if dir == "" {
			continue
		}
		file, err := os.CreateTemp(dir, "dbb-temp-*")
		if err != nil {
			continue
		}
		name := file.Name()
		file.Close()
		os.Remove(name)
		return dir
	}
	return ""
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
	if tempDir() == "" {
		query.Add("_pragma", "temp_store(MEMORY)")
	}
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

func notificationDecisionSchema(postgres bool) string {
	identity := "INTEGER PRIMARY KEY AUTOINCREMENT"
	if postgres {
		identity = "BIGSERIAL PRIMARY KEY"
	}
	return fmt.Sprintf(`CREATE TABLE IF NOT EXISTS notification_decisions (
		id %s,
		event_id BIGINT NOT NULL REFERENCES notification_events (id) ON DELETE CASCADE,
		channel TEXT NOT NULL,
		destination_key TEXT NOT NULL DEFAULT '',
		decision TEXT NOT NULL CHECK (decision IN ('selected', 'suppressed')),
		reason TEXT NOT NULL DEFAULT '',
		occurred_at_ns BIGINT NOT NULL,
		UNIQUE (event_id, channel, destination_key)
	)`, identity)
}

func notificationDigestSchema(postgres bool) string {
	identity := "INTEGER PRIMARY KEY AUTOINCREMENT"
	if postgres {
		identity = "BIGSERIAL PRIMARY KEY"
	}
	return fmt.Sprintf(`CREATE TABLE IF NOT EXISTS notification_digest_items (
		id %s,
		event_id BIGINT NOT NULL REFERENCES notification_events (id) ON DELETE CASCADE,
		channel TEXT NOT NULL,
		destination_key TEXT NOT NULL DEFAULT '',
		created_at_ns BIGINT NOT NULL,
		digest_event_id BIGINT REFERENCES notification_events (id) ON DELETE SET NULL,
		UNIQUE (event_id, channel, destination_key)
	)`, identity)
}

func notificationDigestStateSchema(postgres bool) string {
	return `CREATE TABLE IF NOT EXISTS notification_digest_state (
		channel TEXT NOT NULL,
		destination_key TEXT NOT NULL DEFAULT '',
		next_digest_at_ns BIGINT NOT NULL,
		last_digest_at_ns BIGINT,
		last_sent_at_ns BIGINT,
		PRIMARY KEY (channel, destination_key)
	)`
}

func notificationSchemaStatements(postgres bool) []string {
	identity := "INTEGER PRIMARY KEY AUTOINCREMENT"
	if postgres {
		identity = "BIGSERIAL PRIMARY KEY"
	}
	return []string{
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS notification_events (
			id %s,
			event_key TEXT NOT NULL UNIQUE,
			run_id TEXT,
			event_type TEXT NOT NULL,
			severity TEXT NOT NULL DEFAULT 'info',
			job_name TEXT NOT NULL DEFAULT '',
			engine TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT '',
			task_id TEXT NOT NULL DEFAULT '',
			task_seq INTEGER NOT NULL DEFAULT 0,
			task_kind TEXT NOT NULL DEFAULT '',
			task_name TEXT NOT NULL DEFAULT '',
			payload_json TEXT NOT NULL DEFAULT '{}',
			occurred_at_ns BIGINT NOT NULL,
			created_at_ns BIGINT NOT NULL
		)`, identity),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS notification_outbox (
			id %s,
			event_id BIGINT NOT NULL REFERENCES notification_events (id) ON DELETE CASCADE,
			channel TEXT NOT NULL,
			destination_key TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL CHECK (status IN ('queued', 'sending', 'sent', 'failed', 'dead')),
			attempt_count INTEGER NOT NULL DEFAULT 0,
			next_attempt_at_ns BIGINT NOT NULL,
			dedupe_key TEXT NOT NULL DEFAULT '',
			last_error TEXT NOT NULL DEFAULT '',
			created_at_ns BIGINT NOT NULL,
			sent_at_ns BIGINT,
			UNIQUE (event_id, channel, destination_key, dedupe_key)
		)`, identity),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS notification_attempts (
			id %s,
			outbox_id BIGINT NOT NULL REFERENCES notification_outbox (id) ON DELETE CASCADE,
			attempt INTEGER NOT NULL,
			status TEXT NOT NULL,
			error_message TEXT NOT NULL DEFAULT '',
			duration_ms BIGINT NOT NULL DEFAULT 0,
			occurred_at_ns BIGINT NOT NULL
		)`, identity),
		`CREATE INDEX IF NOT EXISTS notification_outbox_due_idx ON notification_outbox (status, next_attempt_at_ns)`,
		`CREATE INDEX IF NOT EXISTS notification_attempts_outbox_idx ON notification_attempts (outbox_id, attempt)`,
		notificationDecisionSchema(postgres),
		notificationDigestSchema(postgres),
		notificationDigestStateSchema(postgres),
		`CREATE INDEX IF NOT EXISTS notification_decisions_event_idx ON notification_decisions (event_id)`,
		`CREATE INDEX IF NOT EXISTS notification_digest_pending_idx ON notification_digest_items (channel, destination_key, digest_event_id, created_at_ns)`,
	}
}

func ensureNotificationTables(ctx context.Context, db *sql.DB) error {
	statements := notificationSchemaStatements(false)
	for _, statement := range statements {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("ensure notification tables: %w", err)
		}
	}
	if _, err := db.ExecContext(ctx, "ALTER TABLE notification_digest_state ADD COLUMN last_sent_at_ns BIGINT"); err != nil {
		if !strings.Contains(err.Error(), "duplicate column") {
			return fmt.Errorf("ensure notification digest state: %w", err)
		}
	}
	log.Debug("journal", "notification tables ensured", "statements", len(statements))
	return nil
}

func schemaStatements(postgres bool) []string {
	identity := "INTEGER PRIMARY KEY AUTOINCREMENT"
	if postgres {
		identity = "BIGSERIAL PRIMARY KEY"
	}
	statements := []string{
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
			instance_id TEXT NOT NULL DEFAULT '',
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
			instance_id TEXT NOT NULL DEFAULT '',
			payload_json TEXT NOT NULL DEFAULT '{}',
			UNIQUE (run_id, sequence)
		)`, identity),
		fmt.Sprintf(`CREATE TABLE run_tasks (
			id %s,
			run_id TEXT NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
			task_id TEXT NOT NULL,
			task_seq INTEGER NOT NULL,
			phase TEXT NOT NULL DEFAULT 'phase',
			name TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL CHECK (status IN ('queued', 'running', 'succeeded', 'failed', 'skipped', 'cancelled', 'timed_out', 'interrupted')),
			attempt INTEGER NOT NULL DEFAULT 1,
			depends_on_json TEXT NOT NULL DEFAULT '[]',
			queued_at_ns BIGINT NOT NULL,
			started_at_ns BIGINT,
			finished_at_ns BIGINT,
			error_category TEXT NOT NULL DEFAULT '',
			error_message TEXT NOT NULL DEFAULT '',
			metrics_json TEXT NOT NULL DEFAULT '{}',
			created_at_ns BIGINT NOT NULL,
			updated_at_ns BIGINT NOT NULL,
			UNIQUE (run_id, task_id)
		)`, identity),
		`CREATE INDEX run_tasks_run_seq_idx ON run_tasks (run_id, task_seq)`,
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
			instance_id TEXT NOT NULL DEFAULT '',
			payload_json TEXT NOT NULL DEFAULT '{}'
		)`, identity),
		fmt.Sprintf(`CREATE TABLE run_artifacts (
			id %s,
			run_id TEXT NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
			storage_key TEXT NOT NULL DEFAULT '',
			artifact_path TEXT NOT NULL,
			sidecar_path TEXT NOT NULL,
			sidecar_schema_version INTEGER NOT NULL DEFAULT 0,
			sidecar_hash TEXT NOT NULL DEFAULT '',
			sidecar_json TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'ok',
			error_category TEXT NOT NULL DEFAULT '',
			error_message TEXT NOT NULL DEFAULT '',
			database_name TEXT NOT NULL DEFAULT '',
			source_host TEXT NOT NULL DEFAULT '',
			strategy TEXT NOT NULL DEFAULT '',
			base_artifact TEXT NOT NULL DEFAULT '',
			chain_depth INTEGER NOT NULL DEFAULT 0,
			raw_size BIGINT NOT NULL DEFAULT 0,
			stored_size BIGINT NOT NULL DEFAULT 0,
			compression TEXT NOT NULL DEFAULT '',
			encryption_type TEXT NOT NULL DEFAULT '',
			checksums_json TEXT NOT NULL DEFAULT '{}',
			checksum_algorithm TEXT NOT NULL DEFAULT '',
			compressed_checksum TEXT NOT NULL DEFAULT '',
			uncompressed_checksum TEXT NOT NULL DEFAULT '',
			server_engine TEXT NOT NULL DEFAULT '',
			server_version TEXT NOT NULL DEFAULT '',
			server_arch TEXT NOT NULL DEFAULT '',
			duration_ms BIGINT NOT NULL DEFAULT 0,
			tool_version TEXT NOT NULL DEFAULT '',
			tool_edition TEXT NOT NULL DEFAULT '',
			created_at_ns BIGINT NOT NULL,
			UNIQUE (run_id, storage_key, artifact_path)
		)`, identity),
		`CREATE INDEX run_artifacts_run_idx ON run_artifacts (run_id, created_at_ns DESC)`,
		`CREATE INDEX tool_events_type_time_idx ON tool_events (type, occurred_at_ns DESC)`,
	}
	return append(statements, notificationSchemaStatements(postgres)...)
}
