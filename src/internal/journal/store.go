// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const (
	StatusQueued      = "queued"
	StatusRunning     = "running"
	StatusSucceeded   = "succeeded"
	StatusFailed      = "failed"
	StatusSkipped     = "skipped"
	StatusCancelled   = "cancelled"
	StatusTimedOut    = "timed_out"
	StatusInterrupted = "interrupted"
)

var ErrRunState = errors.New("run is not in the expected state")

type Run struct {
	ID            string
	JobName       string
	JobRevision   string
	Trigger       string
	Engine        string
	Status        string
	Attempt       int
	QueuedAt      time.Time
	StartedAt     time.Time
	FinishedAt    time.Time
	ErrorCategory string
	ErrorMessage  string
	MetricsJSON   string
	ToolVersion   string
	ToolCommit    string
	ToolBuildDate string
	ToolEdition   string
	ExecutionMode string
	Environment   string
	Hostname      string
}

type Invocation struct {
	ExecutionMode string
	Environment   string
	Hostname      string
}

type ToolEvent struct {
	ID              int64
	Type            string
	OccurredAt      time.Time
	ToolVersion     string
	ToolCommit      string
	ToolBuildDate   string
	ToolEdition     string
	PreviousVersion string
	ExecutionMode   string
	Environment     string
	Hostname        string
	PayloadJSON     string
}

type Store struct {
	db      *sql.DB
	dialect Dialect
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return s.db.ExecContext(ctx, rebind(s.dialect, query), args...)
}

func (s *Store) query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return s.db.QueryContext(ctx, rebind(s.dialect, query), args...)
}

func (s *Store) queryRow(ctx context.Context, query string, args ...any) *sql.Row {
	return s.db.QueryRowContext(ctx, rebind(s.dialect, query), args...)
}

func (s *Store) CreateRun(ctx context.Context, run Run) error {
	if run.ID == "" {
		return errors.New("run id is required")
	}
	if run.JobName == "" {
		return errors.New("job name is required")
	}
	if run.Trigger == "" {
		return errors.New("run trigger is required")
	}
	if run.Engine == "" {
		return errors.New("run engine is required")
	}
	if run.QueuedAt.IsZero() {
		run.QueuedAt = time.Now().UTC()
	}
	if run.Attempt < 1 {
		run.Attempt = 1
	}
	if run.MetricsJSON == "" {
		run.MetricsJSON = "{}"
	}
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin create run: %w", err)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, rebind(s.dialect, `INSERT INTO runs
		(id, job_name, job_revision, trigger_name, engine, status, attempt, queued_at_ns,
		 metrics_json, tool_version, tool_commit, tool_build_date, tool_edition,
		 execution_mode, environment, hostname, created_at_ns, updated_at_ns)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		run.ID, run.JobName, run.JobRevision, run.Trigger, run.Engine, StatusQueued,
		run.Attempt, run.QueuedAt.UTC().UnixNano(), run.MetricsJSON,
		run.ToolVersion, run.ToolCommit, run.ToolBuildDate, run.ToolEdition,
		run.ExecutionMode, run.Environment, run.Hostname, now.UnixNano(), now.UnixNano())
	if err != nil {
		return fmt.Errorf("create run: %w", err)
	}
	if err := appendEventTx(ctx, tx, s.dialect, run.ID, StatusQueued, "scheduler", run.QueuedAt, "{}"); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit create run: %w", err)
	}
	return nil
}

func (s *Store) MarkRunning(ctx context.Context, runID string, startedAt time.Time) error {
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin start run: %w", err)
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, rebind(s.dialect, `UPDATE runs
		SET status = ?, started_at_ns = ?, updated_at_ns = ?
		WHERE id = ? AND status = ?`),
		StatusRunning, startedAt.UTC().UnixNano(), time.Now().UTC().UnixNano(), runID, StatusQueued)
	if err != nil {
		return fmt.Errorf("start run: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check start run: %w", err)
	}
	if affected != 1 {
		return ErrRunState
	}
	if err := appendEventTx(ctx, tx, s.dialect, runID, StatusRunning, "scheduler", startedAt, "{}"); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit start run: %w", err)
	}
	return nil
}

func (s *Store) FinishRun(ctx context.Context, runID, status, category, message string, finishedAt time.Time) error {
	if !terminalStatus(status) {
		return fmt.Errorf("invalid terminal run status %q", status)
	}
	if finishedAt.IsZero() {
		finishedAt = time.Now().UTC()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin finish run: %w", err)
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, rebind(s.dialect, `UPDATE runs
		SET status = ?, finished_at_ns = ?, error_category = ?, error_message = ?, updated_at_ns = ?
		WHERE id = ? AND status IN (?, ?)`),
		status, finishedAt.UTC().UnixNano(), category, message, time.Now().UTC().UnixNano(),
		runID, StatusQueued, StatusRunning)
	if err != nil {
		return fmt.Errorf("finish run: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check finish run: %w", err)
	}
	if affected != 1 {
		return ErrRunState
	}
	payload, err := encodePayload(map[string]any{"category": category, "message": message})
	if err != nil {
		return fmt.Errorf("encode finish event: %w", err)
	}
	if err := appendEventTx(ctx, tx, s.dialect, runID, status, "scheduler", finishedAt, payload); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit finish run: %w", err)
	}
	return nil
}

func (s *Store) AppendEvent(ctx context.Context, runID, eventType, actor string, occurredAt time.Time, payload map[string]any) error {
	if eventType == "" {
		return errors.New("event type is required")
	}
	if occurredAt.IsZero() {
		occurredAt = time.Now().UTC()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin append event: %w", err)
	}
	defer tx.Rollback()
	encoded, err := encodePayload(payload)
	if err != nil {
		return fmt.Errorf("encode event: %w", err)
	}
	if err := appendEventTx(ctx, tx, s.dialect, runID, eventType, actor, occurredAt, encoded); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit append event: %w", err)
	}
	return nil
}

func appendEventTx(ctx context.Context, tx *sql.Tx, dialect Dialect, runID, eventType, actor string, occurredAt time.Time, payload string) error {
	var sequence int
	if err := tx.QueryRowContext(ctx, rebind(dialect, `SELECT COALESCE(MAX(sequence), 0) + 1 FROM run_events WHERE run_id = ?`), runID).Scan(&sequence); err != nil {
		return fmt.Errorf("allocate event sequence: %w", err)
	}
	_, err := tx.ExecContext(ctx, rebind(dialect, `INSERT INTO run_events
		(run_id, sequence, type, actor, occurred_at_ns, payload_json)
		VALUES (?, ?, ?, ?, ?, ?)`),
		runID, sequence, eventType, actor, occurredAt.UTC().UnixNano(), payload)
	if err != nil {
		return fmt.Errorf("append event: %w", err)
	}
	return nil
}

func (s *Store) Run(ctx context.Context, runID string) (Run, error) {
	row := s.queryRow(ctx, `SELECT
		id, job_name, job_revision, trigger_name, engine, status, attempt,
		queued_at_ns, started_at_ns, finished_at_ns, error_category, error_message, metrics_json, tool_version, tool_commit, tool_build_date, tool_edition, execution_mode, environment, hostname
		FROM runs WHERE id = ?`, runID)
	return scanRun(row)
}

func (s *Store) RecentRuns(ctx context.Context, jobName string) ([]Run, error) {
	query := `SELECT
		id, job_name, job_revision, trigger_name, engine, status, attempt,
		queued_at_ns, started_at_ns, finished_at_ns, error_category, error_message, metrics_json, tool_version, tool_commit, tool_build_date, tool_edition, execution_mode, environment, hostname
		FROM runs`
	var args []any
	if jobName != "" {
		query += " WHERE job_name = ?"
		args = append(args, jobName)
	}
	query += fmt.Sprintf(" ORDER BY queued_at_ns DESC, id DESC LIMIT %d", 0xA)
	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list recent runs: %w", err)
	}
	defer rows.Close()
	var runs []Run
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

func (s *Store) ActiveRuns(ctx context.Context) ([]Run, error) {
	rows, err := s.query(ctx, `SELECT
		id, job_name, job_revision, trigger_name, engine, status, attempt,
		queued_at_ns, started_at_ns, finished_at_ns, error_category, error_message, metrics_json, tool_version, tool_commit, tool_build_date, tool_edition, execution_mode, environment, hostname
		FROM runs WHERE status IN (?, ?) ORDER BY queued_at_ns DESC, id DESC`, StatusQueued, StatusRunning)
	if err != nil {
		return nil, fmt.Errorf("list active runs: %w", err)
	}
	defer rows.Close()
	var runs []Run
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

func (s *Store) AppendToolEvent(ctx context.Context, event ToolEvent) error {
	if event.Type == "" {
		return errors.New("tool event type is required")
	}
	if event.OccurredAt.IsZero() {
		event.OccurredAt = time.Now().UTC()
	}
	if event.PayloadJSON == "" {
		event.PayloadJSON = "{}"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin append tool event: %w", err)
	}
	defer tx.Rollback()
	if err := appendToolEventTx(ctx, tx, s.dialect, event); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit append tool event: %w", err)
	}
	return nil
}

func (s *Store) RecordStartup(ctx context.Context, event ToolEvent) error {
	if event.Type == "" {
		event.Type = "startup"
	}
	if event.OccurredAt.IsZero() {
		event.OccurredAt = time.Now().UTC()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin record startup: %w", err)
	}
	defer tx.Rollback()
	var previous string
	err = tx.QueryRowContext(ctx, rebind(s.dialect, `SELECT tool_version FROM tool_events
		WHERE tool_version <> '' ORDER BY occurred_at_ns DESC, id DESC LIMIT 1`)).Scan(&previous)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read previous tool version: %w", err)
	}
	if previous != "" && previous != event.ToolVersion {
		upgrade := event
		upgrade.Type = "version_upgrade"
		upgrade.PreviousVersion = previous
		if err := appendToolEventTx(ctx, tx, s.dialect, upgrade); err != nil {
			return err
		}
	}
	if err := appendToolEventTx(ctx, tx, s.dialect, event); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit record startup: %w", err)
	}
	return nil
}

func appendToolEventTx(ctx context.Context, tx *sql.Tx, dialect Dialect, event ToolEvent) error {
	if event.Type == "" {
		return errors.New("tool event type is required")
	}
	if event.OccurredAt.IsZero() {
		event.OccurredAt = time.Now().UTC()
	}
	if event.PayloadJSON == "" {
		event.PayloadJSON = "{}"
	}
	_, err := tx.ExecContext(ctx, rebind(dialect, `INSERT INTO tool_events
		(type, occurred_at_ns, tool_version, tool_commit, tool_build_date, tool_edition, previous_version,
		 execution_mode, environment, hostname, payload_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		event.Type, event.OccurredAt.UTC().UnixNano(), event.ToolVersion, event.ToolCommit,
		event.ToolBuildDate, event.ToolEdition, event.PreviousVersion, event.ExecutionMode, event.Environment,
		event.Hostname, event.PayloadJSON)
	if err != nil {
		return fmt.Errorf("append tool event: %w", err)
	}
	return nil
}

func (s *Store) ListToolEvents(ctx context.Context, eventType string, limit int) ([]ToolEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	query := `SELECT id, type, occurred_at_ns, tool_version, tool_commit, tool_build_date, tool_edition,
		previous_version, execution_mode, environment, hostname, payload_json
		FROM tool_events`
	var args []any
	if eventType != "" {
		query += " WHERE type = ?"
		args = append(args, eventType)
	}
	query += " ORDER BY occurred_at_ns DESC, id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list tool events: %w", err)
	}
	defer rows.Close()
	var events []ToolEvent
	for rows.Next() {
		var event ToolEvent
		var occurredAt int64
		if err := rows.Scan(&event.ID, &event.Type, &occurredAt, &event.ToolVersion,
			&event.ToolCommit, &event.ToolBuildDate, &event.ToolEdition, &event.PreviousVersion,
			&event.ExecutionMode, &event.Environment, &event.Hostname, &event.PayloadJSON); err != nil {
			return nil, fmt.Errorf("scan tool event: %w", err)
		}
		event.OccurredAt = time.Unix(0, occurredAt).UTC()
		events = append(events, event)
	}
	return events, rows.Err()
}

func (s *Store) LatestToolVersion(ctx context.Context) (string, error) {
	var version string
	err := s.queryRow(ctx, `SELECT tool_version FROM tool_events
		WHERE tool_version <> '' ORDER BY occurred_at_ns DESC, id DESC LIMIT 1`).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read latest tool version: %w", err)
	}
	return version, nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanRun(row scanner) (Run, error) {
	var run Run
	var queuedAt int64
	var startedAt, finishedAt sql.NullInt64
	if err := row.Scan(
		&run.ID, &run.JobName, &run.JobRevision, &run.Trigger, &run.Engine, &run.Status, &run.Attempt,
		&queuedAt, &startedAt, &finishedAt, &run.ErrorCategory, &run.ErrorMessage, &run.MetricsJSON,
		&run.ToolVersion, &run.ToolCommit, &run.ToolBuildDate, &run.ToolEdition,
		&run.ExecutionMode, &run.Environment, &run.Hostname,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Run{}, err
		}
		return Run{}, fmt.Errorf("scan run: %w", err)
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

func terminalStatus(status string) bool {
	switch status {
	case StatusSucceeded, StatusFailed, StatusSkipped, StatusCancelled, StatusTimedOut, StatusInterrupted:
		return true
	default:
		return false
	}
}

func encodePayload(payload map[string]any) (string, error) {
	if len(payload) == 0 {
		return "{}", nil
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return string(data), nil
}
