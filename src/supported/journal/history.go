// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: LicenseRef-NSLv1

// This file is part of the Supported (Supporter) edition of db-backup and is
// licensed under the Nfrastack Supporter License v1 (NSLv1).
// It is excluded from the Community build. !community.

//go:build !community

package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/license"
)

type Filter = journal.HistoryFilter
type ArtifactFilter = journal.ArtifactFilter

type Event = journal.Event

type EventFilter = journal.EventFilter

type Store struct {
	db      *sql.DB
	dialect journal.Dialect
}

func Open(stateDir string) (*Store, error) {
	return OpenConfig(journal.Config{Type: "sqlite", StateDir: stateDir, ReadOnly: true})
}

func OpenConfig(cfg journal.Config) (*Store, error) {
	if cfg.Disabled {
		return nil, journal.ErrJournalDisabled
	}
	db, dialect, err := journal.OpenDB(cfg)
	if err != nil {
		return nil, err
	}
	if err := dialect.Initialize(context.Background(), db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, dialect: dialect}, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return s.db.QueryContext(ctx, s.dialect.Rebind(query), args...)
}

func (s *Store) queryRow(ctx context.Context, query string, args ...any) *sql.Row {
	return s.db.QueryRowContext(ctx, s.dialect.Rebind(query), args...)
}

func (s *Store) Run(ctx context.Context, runID string) (journal.Run, error) {
	row := s.queryRow(ctx, `SELECT
		id, job_name, job_revision, trigger_name, engine, status, attempt,
		queued_at_ns, started_at_ns, finished_at_ns, error_category, error_message, metrics_json, tool_version, tool_commit, tool_build_date, tool_edition, execution_mode, environment, hostname, instance_id
		FROM runs WHERE id = ?`, runID)
	return scanRun(row)
}

func (s *Store) ListRuns(ctx context.Context, filter Filter) ([]journal.Run, error) {
	var where []string
	var args []any
	if filter.JobName != "" {
		where = append(where, "job_name = ?")
		args = append(args, filter.JobName)
	}
	if filter.Status != "" {
		where = append(where, "status = ?")
		args = append(args, filter.Status)
	}
	if !filter.Since.IsZero() {
		where = append(where, "queued_at_ns >= ?")
		args = append(args, filter.Since.UTC().UnixNano())
	}
	if !filter.Until.IsZero() {
		where = append(where, "queued_at_ns <= ?")
		args = append(args, filter.Until.UTC().UnixNano())
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	query := `SELECT
		id, job_name, job_revision, trigger_name, engine, status, attempt,
		queued_at_ns, started_at_ns, finished_at_ns, error_category, error_message, metrics_json, tool_version, tool_commit, tool_build_date, tool_edition, execution_mode, environment, hostname, instance_id
		FROM runs`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY queued_at_ns DESC, id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	defer rows.Close()
	var runs []journal.Run
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

const artifactSelectColumns = `a.id, r.job_name, a.run_id, a.storage_key, a.artifact_path, a.sidecar_path,
	a.sidecar_schema_version, a.sidecar_hash, a.sidecar_json, a.status, a.error_category, a.error_message,
	a.database_name, a.source_host, a.strategy, a.base_artifact, a.chain_depth, a.raw_size, a.stored_size,
	a.compression, a.encryption_type, a.checksums_json, a.checksum_algorithm, a.compressed_checksum,
	a.uncompressed_checksum, a.server_engine, a.server_version, a.server_arch, a.duration_ms,
	a.tool_version, a.tool_edition, a.created_at_ns`

func (s *Store) ListArtifacts(ctx context.Context, filter ArtifactFilter) ([]journal.Artifact, error) {
	query := `SELECT ` + artifactSelectColumns + `
		FROM run_artifacts a JOIN runs r ON r.id = a.run_id`
	var where []string
	var args []any
	if filter.JobName != "" {
		where = append(where, "r.job_name = ?")
		args = append(args, filter.JobName)
	}
	if filter.RunID != "" {
		where = append(where, "a.run_id = ?")
		args = append(args, filter.RunID)
	}
	if filter.DatabaseName != "" {
		where = append(where, "a.database_name = ?")
		args = append(args, filter.DatabaseName)
	}
	if filter.Status != "" {
		where = append(where, "a.status = ?")
		args = append(args, filter.Status)
	}
	if filter.StorageKey != "" {
		where = append(where, "a.storage_key = ?")
		args = append(args, filter.StorageKey)
	}
	if !filter.Since.IsZero() {
		where = append(where, "a.created_at_ns >= ?")
		args = append(args, filter.Since.UTC().UnixNano())
	}
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	query += " ORDER BY a.created_at_ns DESC, a.id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list artifacts: %w", err)
	}
	defer rows.Close()
	var artifacts []journal.Artifact
	for rows.Next() {
		artifact, err := scanArtifact(rows)
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts, artifact)
	}
	return artifacts, rows.Err()
}

func (s *Store) Events(ctx context.Context, runID string, limits ...int) ([]Event, error) {
	limit := 0
	if len(limits) > 0 {
		limit = limits[0]
	}
	if limit <= 0 {
		limit = 1000
	}
	rows, err := s.query(ctx, `SELECT id, run_id, sequence, type, actor, occurred_at_ns, instance_id, payload_json
		FROM run_events WHERE run_id = ? ORDER BY sequence LIMIT ?`, runID, limit)
	if err != nil {
		return nil, fmt.Errorf("list run events: %w", err)
	}
	defer rows.Close()
	var events []Event
	for rows.Next() {
		var event Event
		var occurredAt int64
		if err := rows.Scan(&event.ID, &event.RunID, &event.Sequence, &event.Type, &event.Actor, &occurredAt, &event.InstanceID, &event.PayloadJSON); err != nil {
			return nil, fmt.Errorf("scan run event: %w", err)
		}
		event.OccurredAt = time.Unix(0, occurredAt).UTC()
		events = append(events, event)
	}
	return events, rows.Err()
}

func (s *Store) EventsFiltered(ctx context.Context, filter EventFilter) ([]Event, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 1000
	}
	query := `SELECT id, run_id, sequence, type, actor, occurred_at_ns, instance_id, payload_json
		FROM run_events WHERE 1 = 1`
	var args []any
	if filter.RunID != "" {
		query += " AND run_id = ?"
		args = append(args, filter.RunID)
	}
	if !filter.Since.IsZero() {
		query += " AND occurred_at_ns >= ?"
		args = append(args, filter.Since.UTC().UnixNano())
	}
	if !filter.Until.IsZero() {
		query += " AND occurred_at_ns <= ?"
		args = append(args, filter.Until.UTC().UnixNano())
	}
	if len(filter.Types) > 0 {
		placeholders := make([]string, len(filter.Types))
		for i, eventType := range filter.Types {
			placeholders[i] = "?"
			args = append(args, eventType)
		}
		query += " AND type IN (" + strings.Join(placeholders, ", ") + ")"
	}
	query += " ORDER BY occurred_at_ns, sequence, id LIMIT ?"
	args = append(args, limit)
	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list filtered events: %w", err)
	}
	defer rows.Close()
	var events []Event
	for rows.Next() {
		var event Event
		var occurredAt int64
		if err := rows.Scan(&event.ID, &event.RunID, &event.Sequence, &event.Type, &event.Actor, &occurredAt, &event.InstanceID, &event.PayloadJSON); err != nil {
			return nil, fmt.Errorf("scan run event: %w", err)
		}
		event.OccurredAt = time.Unix(0, occurredAt).UTC()
		events = append(events, event)
	}
	return events, rows.Err()
}

func init() {
	if err := probeCommunityGate(context.Background()); err != nil {
		journal.SetHistoryProvider(func(context.Context, journal.Config, journal.HistoryFilter) ([]journal.Run, error) {
			return nil, err
		})
		journal.SetArtifactHistoryProvider(func(context.Context, journal.Config, journal.ArtifactFilter) ([]journal.Artifact, error) {
			return nil, err
		})
		journal.SetEventProvider(func(context.Context, journal.Config, string, int) ([]journal.Event, error) {
			return nil, err
		})
		journal.SetEventWindowProvider(func(context.Context, journal.Config, journal.EventFilter) ([]journal.Event, error) {
			return nil, err
		})
		return
	}
	journal.SetHistoryProvider(queryHistory)
	journal.SetArtifactHistoryProvider(queryArtifacts)
	journal.SetEventProvider(queryEvents)
	journal.SetEventWindowProvider(queryEventsWindow)
}

func probeCommunityGate(ctx context.Context) error {
	dir, err := os.MkdirTemp("", "dbb-gate")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(dir)
	cfg := journal.Config{Type: "sqlite", StateDir: dir}
	if _, err := journal.CommunityHistory(ctx, cfg, journal.HistoryFilter{Limit: 1 << 30}); err == nil {
		return fmt.Errorf("journal: community history gate failed integrity check")
	}
	if _, err := journal.CommunityArtifactHistory(ctx, cfg, journal.ArtifactFilter{Limit: 1 << 30}); err == nil {
		return fmt.Errorf("journal: community artifact gate failed integrity check")
	}
	return nil
}

func queryHistory(ctx context.Context, cfg journal.Config, filter journal.HistoryFilter) ([]journal.Run, error) {
	advanced := filter.Status != "" || !filter.Since.IsZero() || !filter.Until.IsZero()
	if advanced {
		if _, err := license.RequireValidLicense(); err != nil {
			return nil, fmt.Errorf("filtered history requires a Supporter license: %w", err)
		}
	}
	if !license.Community() {
		if strings.EqualFold(cfg.Type, "sqlite") {
			if _, err := os.Stat(filepath.Join(cfg.StateDir, "dbb.db")); os.IsNotExist(err) {
				return []journal.Run{}, nil
			}
		}
		store, err := OpenConfig(cfg)
		if err != nil {
			return nil, err
		}
		defer store.Close()
		return store.ListRuns(ctx, Filter{
			JobName: filter.JobName,
			Status:  filter.Status,
			Since:   filter.Since,
			Until:   filter.Until,
			Limit:   filter.Limit,
		})
	}
	return journal.CommunityHistory(ctx, cfg, filter)
}

func queryEvents(ctx context.Context, cfg journal.Config, runID string, limit int) ([]journal.Event, error) {
	if _, err := license.RequireValidLicense(); err != nil {
		return nil, fmt.Errorf("full event export requires a Supporter license: %w", err)
	}
	store, err := OpenConfig(cfg)
	if err != nil {
		return nil, err
	}
	defer store.Close()
	if _, err := store.Run(ctx, runID); err != nil {
		return nil, err
	}
	return store.Events(ctx, runID, limit)
}

func queryEventsWindow(ctx context.Context, cfg journal.Config, filter journal.EventFilter) ([]journal.Event, error) {
	if _, err := license.RequireValidLicense(); err != nil {
		return nil, fmt.Errorf("full event export requires a Supporter license: %w", err)
	}
	store, err := OpenConfig(cfg)
	if err != nil {
		return nil, err
	}
	defer store.Close()
	return store.EventsFiltered(ctx, filter)
}

func queryArtifacts(ctx context.Context, cfg journal.Config, filter journal.ArtifactFilter) ([]journal.Artifact, error) {
	advanced := filter.Status != "" || filter.StorageKey != "" || !filter.Since.IsZero()
	if advanced {
		if _, err := license.RequireValidLicense(); err != nil {
			return nil, fmt.Errorf("filtered artifact history requires a Supporter license: %w", err)
		}
	}
	if !license.Community() {
		if strings.EqualFold(cfg.Type, "sqlite") {
			if _, err := os.Stat(filepath.Join(cfg.StateDir, "dbb.db")); os.IsNotExist(err) {
				return []journal.Artifact{}, nil
			}
		}
		store, err := OpenConfig(cfg)
		if err != nil {
			return nil, err
		}
		defer store.Close()
		return store.ListArtifacts(ctx, filter)
	}
	return journal.CommunityArtifactHistory(ctx, cfg, filter)
}

type scanner interface {
	Scan(dest ...any) error
}

func scanArtifact(row scanner) (journal.Artifact, error) {
	var artifact journal.Artifact
	var createdAt int64
	if err := row.Scan(
		&artifact.ID, &artifact.JobName, &artifact.RunID, &artifact.StorageKey, &artifact.ArtifactPath,
		&artifact.SidecarPath, &artifact.SidecarSchemaVersion, &artifact.SidecarHash, &artifact.SidecarJSON,
		&artifact.Status, &artifact.ErrorCategory, &artifact.ErrorMessage,
		&artifact.DatabaseName, &artifact.SourceHost, &artifact.Strategy, &artifact.BaseArtifact,
		&artifact.ChainDepth, &artifact.RawSize, &artifact.StoredSize, &artifact.Compression,
		&artifact.EncryptionType, &artifact.ChecksumsJSON, &artifact.ChecksumAlgorithm,
		&artifact.CompressedChecksum, &artifact.UncompressedChecksum, &artifact.ServerEngine,
		&artifact.ServerVersion, &artifact.ServerArch, &artifact.DurationMS,
		&artifact.ToolVersion, &artifact.ToolEdition, &createdAt,
	); err != nil {
		return journal.Artifact{}, fmt.Errorf("scan artifact: %w", err)
	}
	artifact.CreatedAt = time.Unix(0, createdAt).UTC()
	return artifact, nil
}

func scanRun(row scanner) (journal.Run, error) {
	var run journal.Run
	var queuedAt int64
	var startedAt, finishedAt sql.NullInt64
	if err := row.Scan(
		&run.ID, &run.JobName, &run.JobRevision, &run.Trigger, &run.Engine, &run.Status, &run.Attempt,
		&queuedAt, &startedAt, &finishedAt, &run.ErrorCategory, &run.ErrorMessage, &run.MetricsJSON,
		&run.ToolVersion, &run.ToolCommit, &run.ToolBuildDate, &run.ToolEdition,
		&run.ExecutionMode, &run.Environment, &run.Hostname, &run.InstanceID,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return journal.Run{}, err
		}
		return journal.Run{}, fmt.Errorf("scan run: %w", err)
	}
	run.QueuedAt = time.Unix(0, queuedAt).UTC()
	if startedAt.Valid {
		run.StartedAt = time.Unix(0, startedAt.Int64).UTC()
	}
	if finishedAt.Valid {
		run.FinishedAt = time.Unix(0, finishedAt.Int64).UTC()
	}
	return run, nil
}
