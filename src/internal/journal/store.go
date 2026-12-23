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
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/log"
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

	EventRunStarted      = "run.started"
	EventRunSucceeded    = "run.succeeded"
	EventRunFailed       = "run.failed"
	EventTaskStarted     = "task.started"
	EventTaskSucceeded   = "task.succeeded"
	EventTaskFailed      = "task.failed"
	EventArtifactCreated = "artifact.created"
	EventArtifactFailed  = "artifact.failed"
	EventDigestReady     = "notification.digest"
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
	InstanceID    string
}

type Invocation struct {
	ExecutionMode string
	Environment   string
	Hostname      string
	InstanceID    string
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
	InstanceID      string
	PayloadJSON     string
}

type Event struct {
	ID          int64
	RunID       string
	Sequence    int
	Type        string
	Actor       string
	OccurredAt  time.Time
	InstanceID  string
	PayloadJSON string
}

type Task struct {
	ID            int64
	RunID         string
	TaskID        string
	TaskSeq       int
	Phase         string `json:"phase"`
	Name          string
	Status        string
	Attempt       int
	DependsOnJSON string
	QueuedAt      time.Time
	StartedAt     time.Time
	FinishedAt    time.Time
	ErrorCategory string
	ErrorMessage  string
	MetricsJSON   string
}

type Artifact struct {
	ID                   int64
	RunID                string
	JobName              string
	StorageKey           string
	ArtifactPath         string
	SidecarPath          string
	SidecarSchemaVersion int
	SidecarHash          string
	SidecarJSON          string
	Status               string
	ErrorCategory        string
	ErrorMessage         string
	DatabaseName         string
	SourceHost           string
	Strategy             string
	BaseArtifact         string
	ChainDepth           int
	RawSize              int64
	StoredSize           int64
	Compression          string
	EncryptionType       string
	ChecksumsJSON        string
	ChecksumAlgorithm    string
	CompressedChecksum   string
	UncompressedChecksum string
	ServerEngine         string
	ServerVersion        string
	ServerArch           string
	DurationMS           int64
	ToolVersion          string
	ToolEdition          string
	CreatedAt            time.Time
}

type Store struct {
	db         *sql.DB
	dialect    Dialect
	instanceID string
}

func (s *Store) InstanceID() string {
	if s == nil {
		return ""
	}
	return s.instanceID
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
	if run.InstanceID == "" {
		run.InstanceID = s.instanceID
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
		 execution_mode, environment, hostname, instance_id, created_at_ns, updated_at_ns)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		run.ID, run.JobName, run.JobRevision, run.Trigger, run.Engine, StatusQueued,
		run.Attempt, run.QueuedAt.UTC().UnixNano(), run.MetricsJSON,
		run.ToolVersion, run.ToolCommit, run.ToolBuildDate, run.ToolEdition,
		run.ExecutionMode, run.Environment, run.Hostname, run.InstanceID, now.UnixNano(), now.UnixNano())
	if err != nil {
		return fmt.Errorf("create run: %w", err)
	}
	if err := appendEventTx(ctx, tx, s.dialect, run.ID, StatusQueued, "scheduler", run.QueuedAt, "{}"); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit create run: %w", err)
	}
	log.Debug("journal", "run created", "run_id", run.ID, "job", run.JobName, "engine", run.Engine, "trigger", run.Trigger)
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
	log.Debug("journal", "run started", "run_id", runID)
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
		takeBufferedLogs(runID)
		return ErrRunState
	}
	if err := flushBufferedLogsTx(ctx, tx, s.dialect, runID); err != nil {
		return fmt.Errorf("flush buffered logs: %w", err)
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
	log.Debug("journal", "run finished", "run_id", runID, "status", status, "category", category)
	pruneOldLogEvents(ctx, s.db, s.dialect)
	pruneOldRuns(ctx, s.db, s.dialect)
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
	log.Trace("journal", "event appended", "run_id", runID, "type", eventType, "actor", actor)
	return nil
}

func appendEventTx(ctx context.Context, tx *sql.Tx, dialect Dialect, runID, eventType, actor string, occurredAt time.Time, payload string) error {
	var sequence int
	if err := tx.QueryRowContext(ctx, rebind(dialect, `SELECT COALESCE(MAX(sequence), 0) + 1 FROM run_events WHERE run_id = ?`), runID).Scan(&sequence); err != nil {
		return fmt.Errorf("allocate event sequence: %w", err)
	}
	var instanceID string
	_ = tx.QueryRowContext(ctx, rebind(dialect, `SELECT instance_id FROM runs WHERE id = ?`), runID).Scan(&instanceID)
	_, err := tx.ExecContext(ctx, rebind(dialect, `INSERT INTO run_events
		(run_id, sequence, type, actor, occurred_at_ns, instance_id, payload_json)
		VALUES (?, ?, ?, ?, ?, ?, ?)`),
		runID, sequence, eventType, actor, occurredAt.UTC().UnixNano(), instanceID, payload)
	if err != nil {
		return fmt.Errorf("append event: %w", err)
	}
	return nil
}

func (s *Store) Run(ctx context.Context, runID string) (Run, error) {
	row := s.queryRow(ctx, `SELECT
		id, job_name, job_revision, trigger_name, engine, status, attempt,
		queued_at_ns, started_at_ns, finished_at_ns, error_category, error_message, metrics_json, tool_version, tool_commit, tool_build_date, tool_edition, execution_mode, environment, hostname, instance_id
		FROM runs WHERE id = ?`, runID)
	return scanRun(row)
}

var ErrRunAmbiguous = errors.New("run ID is ambiguous")

func (s *Store) RunsByIDPrefix(ctx context.Context, prefix string, limit int) ([]Run, error) {
	if limit <= 0 || limit > 100 {
		limit = 10
	}
	esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	rows, err := s.query(ctx, `SELECT
		id, job_name, job_revision, trigger_name, engine, status, attempt,
		queued_at_ns, started_at_ns, finished_at_ns, error_category, error_message, metrics_json, tool_version, tool_commit, tool_build_date, tool_edition, execution_mode, environment, hostname, instance_id
		FROM runs WHERE id LIKE ? ESCAPE '\' ORDER BY queued_at_ns DESC, id DESC LIMIT ?`, esc.Replace(prefix)+"%", limit)
	if err != nil {
		return nil, fmt.Errorf("list runs by ID prefix: %w", err)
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

func (s *Store) ResolveRun(ctx context.Context, input string) (Run, error) {
	if run, err := s.Run(ctx, input); err == nil {
		return run, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return Run{}, err
	}
	matches, err := s.RunsByIDPrefix(ctx, input, 11)
	if err != nil {
		return Run{}, err
	}
	if len(matches) == 0 {
		return Run{}, sql.ErrNoRows
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	shown := matches
	count := fmt.Sprint(len(matches))
	truncated := ""
	if len(shown) > 10 {
		shown = shown[:10]
		count += "+"
		truncated = ", showing newest 10 (refine the prefix for more)"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "run %q is ambiguous (%s matches%s):", input, count, truncated)
	for _, m := range shown {
		fmt.Fprintf(&sb, "\n  %s  %-20s %-10s %s", m.ID, m.JobName, m.Status, m.QueuedAt.Format(time.RFC3339))
	}
	return Run{}, fmt.Errorf("%s: %w", sb.String(), ErrRunAmbiguous)
}

func (s *Store) RunBounds(ctx context.Context) (oldest, newest time.Time, total int, err error) {
	row := s.queryRow(ctx, `SELECT COALESCE(MIN(queued_at_ns), 0), COALESCE(MAX(queued_at_ns), 0), COUNT(*) FROM runs`)
	var minNS, maxNS int64
	if err := row.Scan(&minNS, &maxNS, &total); err != nil {
		return time.Time{}, time.Time{}, 0, fmt.Errorf("run bounds: %w", err)
	}
	if total == 0 {
		return time.Time{}, time.Time{}, 0, nil
	}
	return time.Unix(0, minNS).UTC(), time.Unix(0, maxNS).UTC(), total, nil
}

func (s *Store) CountEvents(ctx context.Context) (int, error) {
	var total int
	if err := s.queryRow(ctx, `SELECT COUNT(*) FROM run_events`).Scan(&total); err != nil {
		return 0, fmt.Errorf("count events: %w", err)
	}
	return total, nil
}

func (s *Store) CountTasks(ctx context.Context) (int, error) {
	var total int
	if err := s.queryRow(ctx, `SELECT COUNT(*) FROM run_tasks`).Scan(&total); err != nil {
		return 0, fmt.Errorf("count tasks: %w", err)
	}
	return total, nil
}

func (s *Store) ArtifactTotals(ctx context.Context) (count int, storedBytes int64, err error) {
	if err := s.queryRow(ctx, `SELECT COUNT(*), COALESCE(SUM(stored_size), 0) FROM run_artifacts`).Scan(&count, &storedBytes); err != nil {
		return 0, 0, fmt.Errorf("artifact totals: %w", err)
	}
	return count, storedBytes, nil
}

func (s *Store) RecentRuns(ctx context.Context, jobName string) ([]Run, error) {
	query := `SELECT
		id, job_name, job_revision, trigger_name, engine, status, attempt,
		queued_at_ns, started_at_ns, finished_at_ns, error_category, error_message, metrics_json, tool_version, tool_commit, tool_build_date, tool_edition, execution_mode, environment, hostname, instance_id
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
		queued_at_ns, started_at_ns, finished_at_ns, error_category, error_message, metrics_json, tool_version, tool_commit, tool_build_date, tool_edition, execution_mode, environment, hostname, instance_id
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
	if event.InstanceID == "" {
		event.InstanceID = s.instanceID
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
	log.Trace("journal", "tool event appended", "type", event.Type, "version", event.ToolVersion)
	return nil
}

func (s *Store) RecordStartup(ctx context.Context, event ToolEvent) error {
	if event.Type == "" {
		event.Type = "startup"
	}
	if event.InstanceID == "" {
		event.InstanceID = s.instanceID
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
	log.Debug("journal", "startup recorded", "type", event.Type, "version", event.ToolVersion)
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
		 execution_mode, environment, hostname, instance_id, payload_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		event.Type, event.OccurredAt.UTC().UnixNano(), event.ToolVersion, event.ToolCommit,
		event.ToolBuildDate, event.ToolEdition, event.PreviousVersion, event.ExecutionMode, event.Environment,
		event.Hostname, event.InstanceID, event.PayloadJSON)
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
		previous_version, execution_mode, environment, hostname, instance_id, payload_json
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
			&event.ExecutionMode, &event.Environment, &event.Hostname, &event.InstanceID, &event.PayloadJSON); err != nil {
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

func (s *Store) Events(ctx context.Context, runID string, limit int) ([]Event, error) {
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

type EventFilter struct {
	RunID string
	Since time.Time
	Until time.Time
	Types []string
	Limit int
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

func (s *Store) CreateTask(ctx context.Context, task Task) error {
	if task.RunID == "" || task.TaskID == "" {
		return errors.New("task run id and task id are required")
	}
	if task.TaskSeq < 1 {
		return errors.New("task sequence must be positive")
	}
	if task.Phase == "" {
		task.Phase = "phase"
	}
	if task.Name == "" {
		task.Name = task.TaskID
	}
	if task.Attempt < 1 {
		task.Attempt = 1
	}
	if task.DependsOnJSON == "" {
		task.DependsOnJSON = "[]"
	}
	if task.MetricsJSON == "" {
		task.MetricsJSON = "{}"
	}
	if task.QueuedAt.IsZero() {
		task.QueuedAt = time.Now().UTC()
	}
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin create task: %w", err)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, rebind(s.dialect, `INSERT INTO run_tasks
		(run_id, task_id, task_seq, phase, name, status, attempt, depends_on_json, queued_at_ns,
		 metrics_json, created_at_ns, updated_at_ns)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		task.RunID, task.TaskID, task.TaskSeq, task.Phase, task.Name, StatusQueued,
		task.Attempt, task.DependsOnJSON, task.QueuedAt.UTC().UnixNano(), task.MetricsJSON,
		now.UnixNano(), now.UnixNano())
	if err != nil {
		return fmt.Errorf("create task: %w", err)
	}
	payload, err := encodePayload(map[string]any{"task_id": task.TaskID, "task_seq": task.TaskSeq, "phase": task.Phase})
	if err != nil {
		return err
	}
	if err := appendEventTx(ctx, tx, s.dialect, task.RunID, "task_queued", "runner", task.QueuedAt, payload); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit create task: %w", err)
	}
	log.Debug("journal", "task created", "run_id", task.RunID, "task_id", task.TaskID)
	return nil
}

func (s *Store) StartTask(ctx context.Context, runID, taskID string, startedAt time.Time) error {
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin start task: %w", err)
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, rebind(s.dialect, `UPDATE run_tasks
		SET status = ?, started_at_ns = ?, updated_at_ns = ?
		WHERE run_id = ? AND task_id = ? AND status = ?`),
		StatusRunning, startedAt.UTC().UnixNano(), time.Now().UTC().UnixNano(), runID, taskID, StatusQueued)
	if err != nil {
		return fmt.Errorf("start task: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check start task: %w", err)
	}
	if affected != 1 {
		return ErrRunState
	}
	payload, err := encodePayload(map[string]any{"task_id": taskID})
	if err != nil {
		return err
	}
	if err := appendEventTx(ctx, tx, s.dialect, runID, "task_running", "runner", startedAt, payload); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit start task: %w", err)
	}
	log.Debug("journal", "task started", "run_id", runID, "task_id", taskID)
	return nil
}

func (s *Store) FinishTask(ctx context.Context, runID, taskID, status, category, message string, finishedAt time.Time) error {
	if !terminalStatus(status) {
		return fmt.Errorf("invalid terminal task status %q", status)
	}
	if finishedAt.IsZero() {
		finishedAt = time.Now().UTC()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin finish task: %w", err)
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, rebind(s.dialect, `UPDATE run_tasks
		SET status = ?, finished_at_ns = ?, error_category = ?, error_message = ?, updated_at_ns = ?
		WHERE run_id = ? AND task_id = ? AND status IN (?, ?)`),
		status, finishedAt.UTC().UnixNano(), category, message, time.Now().UTC().UnixNano(),
		runID, taskID, StatusQueued, StatusRunning)
	if err != nil {
		return fmt.Errorf("finish task: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check finish task: %w", err)
	}
	if affected != 1 {
		return ErrRunState
	}
	payload, err := encodePayload(map[string]any{"task_id": taskID, "category": category, "message": message})
	if err != nil {
		return err
	}
	if err := appendEventTx(ctx, tx, s.dialect, runID, "task_"+status, "runner", finishedAt, payload); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit finish task: %w", err)
	}
	log.Debug("journal", "task finished", "run_id", runID, "task_id", taskID, "status", status)
	return nil
}

func (s *Store) TasksForRun(ctx context.Context, runID string) ([]Task, error) {
	rows, err := s.query(ctx, `SELECT
		id, run_id, task_id, task_seq, phase, name, status, attempt, depends_on_json,
		queued_at_ns, started_at_ns, finished_at_ns, error_category, error_message, metrics_json
		FROM run_tasks WHERE run_id = ? ORDER BY task_seq, id`, runID)
	if err != nil {
		return nil, fmt.Errorf("list run tasks: %w", err)
	}
	defer rows.Close()
	var tasks []Task
	for rows.Next() {
		var task Task
		var queuedAt int64
		var startedAt, finishedAt sql.NullInt64
		if err := rows.Scan(
			&task.ID, &task.RunID, &task.TaskID, &task.TaskSeq, &task.Phase, &task.Name,
			&task.Status, &task.Attempt, &task.DependsOnJSON, &queuedAt, &startedAt, &finishedAt,
			&task.ErrorCategory, &task.ErrorMessage, &task.MetricsJSON,
		); err != nil {
			return nil, fmt.Errorf("scan run task: %w", err)
		}
		task.QueuedAt = time.Unix(0, queuedAt).UTC()
		if startedAt.Valid {
			task.StartedAt = time.Unix(0, startedAt.Int64).UTC()
		}
		if finishedAt.Valid {
			task.FinishedAt = time.Unix(0, finishedAt.Int64).UTC()
		}
		tasks = append(tasks, task)
	}
	return tasks, rows.Err()
}

func (s *Store) RecordArtifact(ctx context.Context, artifact Artifact) error {
	if artifact.RunID == "" {
		return errors.New("artifact run id is required")
	}
	if artifact.ArtifactPath == "" {
		return errors.New("artifact path is required")
	}
	if artifact.SidecarJSON == "" {
		return errors.New("artifact sidecar data is required")
	}
	if artifact.ChecksumsJSON == "" {
		artifact.ChecksumsJSON = "{}"
	}
	if artifact.Status == "" {
		artifact.Status = "ok"
	}
	now := time.Now().UTC()
	_, err := s.exec(ctx, `INSERT INTO run_artifacts
		(run_id, storage_key, artifact_path, sidecar_path, sidecar_schema_version, sidecar_hash, sidecar_json,
		 status, error_category, error_message,
		 database_name, source_host, strategy, base_artifact, chain_depth, raw_size, stored_size,
		 compression, encryption_type, checksums_json, checksum_algorithm, compressed_checksum,
		 uncompressed_checksum, server_engine, server_version, server_arch, duration_ms,
		 tool_version, tool_edition, created_at_ns)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (run_id, storage_key, artifact_path) DO UPDATE SET
		 sidecar_path = excluded.sidecar_path,
		 sidecar_schema_version = excluded.sidecar_schema_version,
		 sidecar_hash = excluded.sidecar_hash,
		 sidecar_json = excluded.sidecar_json,
		 status = excluded.status,
		 error_category = excluded.error_category,
		 error_message = excluded.error_message,
		 database_name = excluded.database_name,
		 source_host = excluded.source_host,
		 strategy = excluded.strategy,
		 base_artifact = excluded.base_artifact,
		 chain_depth = excluded.chain_depth,
		 raw_size = excluded.raw_size,
		 stored_size = excluded.stored_size,
		 compression = excluded.compression,
		 encryption_type = excluded.encryption_type,
		 checksums_json = excluded.checksums_json,
		 checksum_algorithm = excluded.checksum_algorithm,
		 compressed_checksum = excluded.compressed_checksum,
		 uncompressed_checksum = excluded.uncompressed_checksum,
		 server_engine = excluded.server_engine,
		 server_version = excluded.server_version,
		 server_arch = excluded.server_arch,
		 duration_ms = excluded.duration_ms,
		 tool_version = excluded.tool_version,
		 tool_edition = excluded.tool_edition`,
		artifact.RunID, artifact.StorageKey, artifact.ArtifactPath, artifact.SidecarPath,
		artifact.SidecarSchemaVersion, artifact.SidecarHash, artifact.SidecarJSON,
		artifact.Status, artifact.ErrorCategory, artifact.ErrorMessage,
		artifact.DatabaseName, artifact.SourceHost, artifact.Strategy, artifact.BaseArtifact,
		artifact.ChainDepth, artifact.RawSize, artifact.StoredSize, artifact.Compression,
		artifact.EncryptionType, artifact.ChecksumsJSON, artifact.ChecksumAlgorithm,
		artifact.CompressedChecksum, artifact.UncompressedChecksum, artifact.ServerEngine,
		artifact.ServerVersion, artifact.ServerArch, artifact.DurationMS, artifact.ToolVersion,
		artifact.ToolEdition, now.UnixNano())
	if err != nil {
		return fmt.Errorf("record run artifact: %w", err)
	}
	log.Debug("journal", "artifact recorded", "run_id", artifact.RunID, "database", artifact.DatabaseName, "storage", artifact.StorageKey, "status", artifact.Status)
	return nil
}

const artifactSelectColumns = `a.id, r.job_name, a.run_id, a.storage_key, a.artifact_path, a.sidecar_path,
	a.sidecar_schema_version, a.sidecar_hash, a.sidecar_json, a.status, a.error_category, a.error_message,
	a.database_name, a.source_host, a.strategy, a.base_artifact, a.chain_depth, a.raw_size, a.stored_size,
	a.compression, a.encryption_type, a.checksums_json, a.checksum_algorithm, a.compressed_checksum,
	a.uncompressed_checksum, a.server_engine, a.server_version, a.server_arch, a.duration_ms,
	a.tool_version, a.tool_edition, a.created_at_ns`

func (s *Store) ArtifactsForRun(ctx context.Context, runID string) ([]Artifact, error) {
	rows, err := s.query(ctx, `SELECT `+artifactSelectColumns+`
		FROM run_artifacts a JOIN runs r ON r.id = a.run_id
		WHERE a.run_id = ? ORDER BY a.created_at_ns DESC, a.id DESC`, runID)
	if err != nil {
		return nil, fmt.Errorf("list run artifacts: %w", err)
	}
	defer rows.Close()
	var artifacts []Artifact
	for rows.Next() {
		artifact, err := scanArtifact(rows)
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts, artifact)
	}
	return artifacts, rows.Err()
}

func (s *Store) RecentArtifacts(ctx context.Context, jobName, databaseName, runID string) ([]Artifact, error) {
	query := `SELECT ` + artifactSelectColumns + `
		FROM run_artifacts a JOIN runs r ON r.id = a.run_id`
	var args []any
	var where []string
	if jobName != "" {
		where = append(where, "r.job_name = ?")
		args = append(args, jobName)
	}
	if databaseName != "" {
		where = append(where, "a.database_name = ?")
		args = append(args, databaseName)
	}
	if runID != "" {
		where = append(where, "a.run_id = ?")
		args = append(args, runID)
	}
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += fmt.Sprintf(" ORDER BY a.created_at_ns DESC, a.id DESC LIMIT %d", 0xA)
	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list recent artifacts: %w", err)
	}
	defer rows.Close()
	var artifacts []Artifact
	for rows.Next() {
		artifact, err := scanArtifact(rows)
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts, artifact)
	}
	return artifacts, rows.Err()
}

func scanArtifact(row scanner) (Artifact, error) {
	var artifact Artifact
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
		return Artifact{}, fmt.Errorf("scan run artifact: %w", err)
	}
	artifact.CreatedAt = time.Unix(0, createdAt).UTC()
	return artifact, nil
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
		&run.ExecutionMode, &run.Environment, &run.Hostname, &run.InstanceID,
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

type NotificationEvent struct {
	Key        string
	RunID      string
	Type       string
	Severity   string
	JobName    string
	Engine     string
	Status     string
	TaskID     string
	TaskSeq    int
	TaskKind   string
	TaskName   string
	Payload    map[string]any
	OccurredAt time.Time
}

type NotificationDestination struct {
	Channel    string
	Key        string
	DedupeKey  string
	Suppressed bool
	Reason     string
	Digest     bool
}

type Notification struct {
	ID             int64
	EventID        int64
	EventKey       string
	RunID          string
	OccurredAt     time.Time
	Type           string
	Severity       string
	JobName        string
	Engine         string
	Status         string
	TaskID         string
	TaskSeq        int
	TaskKind       string
	TaskName       string
	PayloadJSON    string
	Channel        string
	DestinationKey string
	DedupeKey      string
	AttemptCount   int
	NextAttemptAt  time.Time
	LastError      string
	DeliveryStatus string
}

type NotificationAttemptRecord struct {
	Attempt      int
	Status       string
	ErrorMessage string
	DurationMS   int64
	OccurredAt   time.Time
}

type NotificationHistoryEntry struct {
	Notification
	Attempts []NotificationAttemptRecord
	Decision string
	Reason   string
}

type NotificationHistoryFilter struct {
	Limit          int
	Decision       string
	Reason         string
	Channel        string
	JobName        string
	EventType      string
	DeliveryStatus string
}

type DigestBatch struct {
	Channel        string
	DestinationKey string
	NextDigestAt   time.Time
	Oldest         time.Time
	Count          int
}

type digestItem struct {
	id          int64
	jobName     string
	eventType   string
	status      string
	taskName    string
	runID       string
	payloadJSON string
	occurredAt  time.Time
}

type DigestState struct {
	NextDigestAt time.Time
	LastDigestAt time.Time
	LastSentAt   time.Time
}

type DigestEvent struct {
	JobName     string
	EventType   string
	Severity    string
	Status      string
	TaskName    string
	RunID       string
	PayloadJSON string
	OccurredAt  time.Time
}

func (s *Store) EnqueueNotification(ctx context.Context, event NotificationEvent, destinations []NotificationDestination) error {
	if event.Key == "" || event.Type == "" {
		return errors.New("notification event key and type are required")
	}
	if event.OccurredAt.IsZero() {
		event.OccurredAt = time.Now().UTC()
	}
	if event.Severity == "" {
		event.Severity = "info"
	}
	payload, err := encodePayload(event.Payload)
	if err != nil {
		return fmt.Errorf("encode notification payload: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin enqueue notification: %w", err)
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	_, err = tx.ExecContext(ctx, rebind(s.dialect, `INSERT INTO notification_events
		(event_key, run_id, event_type, severity, job_name, engine, status,
		 task_id, task_seq, task_kind, task_name, payload_json, occurred_at_ns, created_at_ns)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (event_key) DO NOTHING`),
		event.Key, event.RunID, event.Type, event.Severity, event.JobName, event.Engine,
		event.Status, event.TaskID, event.TaskSeq, event.TaskKind, event.TaskName,
		payload, event.OccurredAt.UTC().UnixNano(), now.UnixNano())
	if err != nil {
		return fmt.Errorf("record notification event: %w", err)
	}
	var eventID int64
	if err := tx.QueryRowContext(ctx, rebind(s.dialect, `SELECT id FROM notification_events WHERE event_key = ?`), event.Key).Scan(&eventID); err != nil {
		return fmt.Errorf("read notification event: %w", err)
	}
	for _, destination := range destinations {
		if destination.Channel == "" {
			return errors.New("notification destination channel is required")
		}
		decision := "selected"
		reason := ""
		if destination.Suppressed {
			decision = "suppressed"
			reason = destination.Reason
		}
		if destination.Digest {
			decision = "suppressed"
			reason = "digest_pending"
		}
		_, err := tx.ExecContext(ctx, rebind(s.dialect, `INSERT INTO notification_decisions
			(event_id, channel, destination_key, decision, reason, occurred_at_ns)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (event_id, channel, destination_key) DO NOTHING`),
			eventID, destination.Channel, destination.Key, decision, reason, now.UnixNano())
		if err != nil {
			return fmt.Errorf("record notification decision: %w", err)
		}
		if destination.Digest {
			_, err := tx.ExecContext(ctx, rebind(s.dialect, `INSERT INTO notification_digest_items
				(event_id, channel, destination_key, created_at_ns)
				VALUES (?, ?, ?, ?)
				ON CONFLICT (event_id, channel, destination_key) DO NOTHING`),
				eventID, destination.Channel, destination.Key, now.UnixNano())
			if err != nil {
				return fmt.Errorf("record notification digest item: %w", err)
			}
			continue
		}
		if destination.Suppressed {
			continue
		}
		_, err = tx.ExecContext(ctx, rebind(s.dialect, `INSERT INTO notification_outbox
			(event_id, channel, destination_key, status, attempt_count, next_attempt_at_ns, dedupe_key, created_at_ns)
			VALUES (?, ?, ?, 'queued', 0, ?, ?, ?)
			ON CONFLICT (event_id, channel, destination_key, dedupe_key) DO NOTHING`),
			eventID, destination.Channel, destination.Key, now.UnixNano(), destination.DedupeKey, now.UnixNano())
		if err != nil {
			return fmt.Errorf("enqueue notification destination: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit enqueue notification: %w", err)
	}
	return nil
}

func (s *Store) DueNotifications(ctx context.Context, now time.Time, limit int) ([]Notification, error) {
	return s.dueNotifications(ctx, now, limit, "")
}

func (s *Store) DueNotificationsForChannel(ctx context.Context, now time.Time, limit int, channel string) ([]Notification, error) {
	return s.dueNotifications(ctx, now, limit, channel)
}

func (s *Store) dueNotifications(ctx context.Context, now time.Time, limit int, channel string) ([]Notification, error) {
	if limit <= 0 {
		limit = 100
	}
	query := `SELECT
		o.id, o.event_id, e.event_key, e.run_id, e.occurred_at_ns, e.event_type, e.severity, e.job_name, e.engine, e.status,
		e.task_id, e.task_seq, e.task_kind, e.task_name, e.payload_json,
		o.channel, o.destination_key, o.dedupe_key, o.attempt_count, o.next_attempt_at_ns, o.last_error, o.status
		FROM notification_outbox o JOIN notification_events e ON e.id = o.event_id
		WHERE o.status IN ('queued', 'failed') AND o.next_attempt_at_ns <= ?`
	args := []any{now.UTC().UnixNano()}
	if channel != "" {
		query += ` AND o.channel = ?`
		args = append(args, channel)
	}
	query += ` ORDER BY o.next_attempt_at_ns, o.id LIMIT ?`
	args = append(args, limit)
	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list due notifications: %w", err)
	}
	defer rows.Close()
	var notifications []Notification
	for rows.Next() {
		var notification Notification
		var runID sql.NullString
		var occurredAt, nextAttemptAt int64
		if err := rows.Scan(
			&notification.ID, &notification.EventID, &notification.EventKey, &runID, &occurredAt, &notification.Type,
			&notification.Severity, &notification.JobName, &notification.Engine, &notification.Status,
			&notification.TaskID, &notification.TaskSeq, &notification.TaskKind, &notification.TaskName,
			&notification.PayloadJSON, &notification.Channel, &notification.DestinationKey,
			&notification.DedupeKey, &notification.AttemptCount, &nextAttemptAt, &notification.LastError, &notification.DeliveryStatus,
		); err != nil {
			return nil, fmt.Errorf("scan notification: %w", err)
		}
		notification.RunID = runID.String
		notification.OccurredAt = time.Unix(0, occurredAt).UTC()
		notification.NextAttemptAt = time.Unix(0, nextAttemptAt).UTC()
		notifications = append(notifications, notification)
	}
	return notifications, rows.Err()
}

func (s *Store) NotificationHistory(ctx context.Context, limit int) ([]NotificationHistoryEntry, error) {
	return s.NotificationHistoryFiltered(ctx, NotificationHistoryFilter{Limit: limit})
}

func (s *Store) NotificationHistoryFiltered(ctx context.Context, filter NotificationHistoryFilter) ([]NotificationHistoryEntry, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	query := `SELECT
		d.event_id, e.event_key, e.run_id, e.occurred_at_ns, e.event_type, e.severity, e.job_name, e.engine, e.status,
		e.task_id, e.task_seq, e.task_kind, e.task_name, e.payload_json,
		d.channel, d.destination_key, d.decision, d.reason,
		o.id, o.dedupe_key, o.attempt_count, o.next_attempt_at_ns, o.last_error, o.status
		FROM notification_decisions d
		JOIN notification_events e ON e.id = d.event_id
		LEFT JOIN notification_outbox o ON o.event_id = d.event_id AND o.channel = d.channel AND o.destination_key = d.destination_key
		WHERE 1 = 1`
	args := []any{}
	for _, condition := range []struct {
		query string
		value string
	}{
		{query: ` AND d.decision = ?`, value: filter.Decision},
		{query: ` AND d.reason = ?`, value: filter.Reason},
		{query: ` AND d.channel = ?`, value: filter.Channel},
		{query: ` AND e.job_name = ?`, value: filter.JobName},
		{query: ` AND e.event_type = ?`, value: filter.EventType},
		{query: ` AND COALESCE(o.status, d.decision) = ?`, value: filter.DeliveryStatus},
	} {
		if condition.value != "" {
			query += condition.query
			args = append(args, condition.value)
		}
	}
	query += ` ORDER BY d.id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list notification history: %w", err)
	}
	var history []NotificationHistoryEntry
	for rows.Next() {
		var item NotificationHistoryEntry
		var runID sql.NullString
		var occurredAt int64
		var outboxID, attemptCount, nextAttemptAt sql.NullInt64
		var dedupeKey, lastError, deliveryStatus sql.NullString
		if err := rows.Scan(
			&item.EventID, &item.EventKey, &runID, &occurredAt, &item.Type,
			&item.Severity, &item.JobName, &item.Engine, &item.Status,
			&item.TaskID, &item.TaskSeq, &item.TaskKind, &item.TaskName,
			&item.PayloadJSON, &item.Channel, &item.DestinationKey, &item.Decision, &item.Reason,
			&outboxID, &dedupeKey, &attemptCount, &nextAttemptAt, &lastError, &deliveryStatus,
		); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan notification history: %w", err)
		}
		item.RunID = runID.String
		item.OccurredAt = time.Unix(0, occurredAt).UTC()
		if outboxID.Valid {
			item.ID = outboxID.Int64
			item.DedupeKey = dedupeKey.String
			item.AttemptCount = int(attemptCount.Int64)
			item.LastError = lastError.String
			item.DeliveryStatus = deliveryStatus.String
			if nextAttemptAt.Valid {
				item.NextAttemptAt = time.Unix(0, nextAttemptAt.Int64).UTC()
			}
		} else {
			item.DeliveryStatus = item.Decision
			item.LastError = item.Reason
		}
		item.Attempts = []NotificationAttemptRecord{}
		history = append(history, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range history {
		if history[i].ID == 0 {
			continue
		}
		attemptRows, err := s.query(ctx, `SELECT attempt, status, error_message, duration_ms, occurred_at_ns
			FROM notification_attempts WHERE outbox_id = ? ORDER BY attempt`, history[i].ID)
		if err != nil {
			return nil, fmt.Errorf("list notification attempts: %w", err)
		}
		for attemptRows.Next() {
			var attempt NotificationAttemptRecord
			var occurredAt int64
			if err := attemptRows.Scan(&attempt.Attempt, &attempt.Status, &attempt.ErrorMessage, &attempt.DurationMS, &occurredAt); err != nil {
				attemptRows.Close()
				return nil, fmt.Errorf("scan notification attempt: %w", err)
			}
			attempt.OccurredAt = time.Unix(0, occurredAt).UTC()
			history[i].Attempts = append(history[i].Attempts, attempt)
		}
		if err := attemptRows.Err(); err != nil {
			attemptRows.Close()
			return nil, err
		}
		if err := attemptRows.Close(); err != nil {
			return nil, err
		}
	}
	return history, nil
}

func (s *Store) HasSentNotification(ctx context.Context, channel, destinationKey, jobName, eventType string, since time.Time) (bool, error) {
	query := `SELECT COUNT(1)
		FROM notification_decisions d
		JOIN notification_events e ON e.id = d.event_id
		JOIN notification_outbox o ON o.event_id = d.event_id AND o.channel = d.channel AND o.destination_key = d.destination_key
		WHERE d.decision = 'selected' AND o.status = 'sent'
		AND d.channel = ? AND d.destination_key = ? AND e.occurred_at_ns >= ?`
	args := []any{channel, destinationKey, since.UTC().UnixNano()}
	if jobName != "" {
		query += ` AND e.job_name = ?`
		args = append(args, jobName)
	}
	if eventType != "" {
		query += ` AND e.event_type = ?`
		args = append(args, eventType)
	}
	var count int
	if err := s.queryRow(ctx, query, args...).Scan(&count); err != nil {
		return false, fmt.Errorf("query sent notification history: %w", err)
	}
	return count > 0, nil
}

func (s *Store) EnsureDigestState(ctx context.Context, channel, destinationKey string, nextDigestAt time.Time) error {
	_, err := s.exec(ctx, `INSERT INTO notification_digest_state
		(channel, destination_key, next_digest_at_ns)
		VALUES (?, ?, ?)
		ON CONFLICT (channel, destination_key) DO NOTHING`,
		channel, destinationKey, nextDigestAt.UTC().UnixNano())
	if err != nil {
		return fmt.Errorf("initialize notification digest state: %w", err)
	}
	return nil
}

func (s *Store) UpdateDigestState(ctx context.Context, channel, destinationKey string, lastDigestAt, nextDigestAt time.Time) error {
	_, err := s.exec(ctx, `UPDATE notification_digest_state
		SET last_digest_at_ns = ?, next_digest_at_ns = ?
		WHERE channel = ? AND destination_key = ?`,
		lastDigestAt.UTC().UnixNano(), nextDigestAt.UTC().UnixNano(), channel, destinationKey)
	if err != nil {
		return fmt.Errorf("update notification digest state: %w", err)
	}
	return nil
}

func (s *Store) DigestState(ctx context.Context, channel, destinationKey string) (DigestState, error) {
	var state DigestState
	var nextDigestAt int64
	var lastDigestAt, lastSentAt sql.NullInt64
	err := s.queryRow(ctx, `SELECT next_digest_at_ns, last_digest_at_ns, last_sent_at_ns
		FROM notification_digest_state WHERE channel = ? AND destination_key = ?`,
		channel, destinationKey).Scan(&nextDigestAt, &lastDigestAt, &lastSentAt)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return state, fmt.Errorf("read notification digest state: %w", err)
	}
	state.NextDigestAt = time.Unix(0, nextDigestAt).UTC()
	if lastDigestAt.Valid {
		state.LastDigestAt = time.Unix(0, lastDigestAt.Int64).UTC()
	}
	if lastSentAt.Valid {
		state.LastSentAt = time.Unix(0, lastSentAt.Int64).UTC()
	}
	return state, nil
}

func (s *Store) DeferDigestState(ctx context.Context, channel, destinationKey string, nextDigestAt time.Time) error {
	_, err := s.exec(ctx, `UPDATE notification_digest_state SET next_digest_at_ns = ?
		WHERE channel = ? AND destination_key = ?`, nextDigestAt.UTC().UnixNano(), channel, destinationKey)
	if err != nil {
		return fmt.Errorf("defer notification digest state: %w", err)
	}
	return nil
}

func (s *Store) DueDigestBatches(ctx context.Context, now time.Time, limit int) ([]DigestBatch, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.query(ctx, `SELECT s.channel, s.destination_key, s.next_digest_at_ns, MIN(i.created_at_ns), COUNT(i.id)
		FROM notification_digest_state s
		LEFT JOIN notification_digest_items i ON i.channel = s.channel AND i.destination_key = s.destination_key AND i.digest_event_id IS NULL
		WHERE s.next_digest_at_ns <= ?
		GROUP BY s.channel, s.destination_key
		ORDER BY s.next_digest_at_ns LIMIT ?`, now.UTC().UnixNano(), limit)
	if err != nil {
		return nil, fmt.Errorf("list due notification digests: %w", err)
	}
	defer rows.Close()
	var batches []DigestBatch
	for rows.Next() {
		var batch DigestBatch
		var nextDigestAt, oldest sql.NullInt64
		if err := rows.Scan(&batch.Channel, &batch.DestinationKey, &nextDigestAt, &oldest, &batch.Count); err != nil {
			return nil, fmt.Errorf("scan due notification digest: %w", err)
		}
		if nextDigestAt.Valid {
			batch.NextDigestAt = time.Unix(0, nextDigestAt.Int64).UTC()
		}
		if oldest.Valid {
			batch.Oldest = time.Unix(0, oldest.Int64).UTC()
		}
		batches = append(batches, batch)
	}
	return batches, rows.Err()
}

func (s *Store) DigestEvents(ctx context.Context, channel, destinationKey string, since time.Time) ([]DigestEvent, error) {
	rows, err := s.query(ctx, `SELECT e.job_name, e.event_type, e.severity, e.status, e.task_name, e.run_id, e.payload_json, e.occurred_at_ns
		FROM notification_digest_items i
		JOIN notification_events e ON e.id = i.event_id
		WHERE i.channel = ? AND i.destination_key = ? AND i.digest_event_id IS NULL AND e.occurred_at_ns >= ?
		ORDER BY e.occurred_at_ns, i.id`, channel, destinationKey, since.UTC().UnixNano())
	if err != nil {
		return nil, fmt.Errorf("list notification digest events: %w", err)
	}
	defer rows.Close()
	var events []DigestEvent
	for rows.Next() {
		var event DigestEvent
		var occurredAt int64
		if err := rows.Scan(&event.JobName, &event.EventType, &event.Severity, &event.Status, &event.TaskName, &event.RunID, &event.PayloadJSON, &occurredAt); err != nil {
			return nil, fmt.Errorf("scan notification digest event: %w", err)
		}
		event.OccurredAt = time.Unix(0, occurredAt).UTC()
		events = append(events, event)
	}
	return events, rows.Err()
}

// FailedTaskEvent is a task failure recorded for one run.
type FailedTaskEvent struct {
	TaskName   string
	Category   string
	Message    string
	OccurredAt time.Time
}

// FailedTaskEvents returns task failures for a run, oldest first.
func (s *Store) FailedTaskEvents(ctx context.Context, runID string) ([]FailedTaskEvent, error) {
	rows, err := s.query(ctx, `SELECT task_name, payload_json, occurred_at_ns
		FROM notification_events
		WHERE run_id = ? AND event_type = 'task.failed'
		ORDER BY occurred_at_ns`, runID)
	if err != nil {
		return nil, fmt.Errorf("list failed task events: %w", err)
	}
	defer rows.Close()
	var events []FailedTaskEvent
	for rows.Next() {
		var event FailedTaskEvent
		var payloadJSON string
		var occurredAt int64
		if err := rows.Scan(&event.TaskName, &payloadJSON, &occurredAt); err != nil {
			return nil, fmt.Errorf("scan failed task event: %w", err)
		}
		var payload struct {
			Category string `json:"category"`
			Message  string `json:"message"`
		}
		_ = json.Unmarshal([]byte(payloadJSON), &payload)
		event.Category = payload.Category
		event.Message = payload.Message
		event.OccurredAt = time.Unix(0, occurredAt).UTC()
		events = append(events, event)
	}
	return events, rows.Err()
}

func (s *Store) CreateDigestBatch(ctx context.Context, channel, destinationKey string, now, since time.Time, allowEmpty bool, summary string, includeTasks bool, customSummary ...bool) (string, int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", 0, fmt.Errorf("begin notification digest batch: %w", err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, rebind(s.dialect, `SELECT i.id, e.job_name, e.event_type, e.status, e.task_name, e.run_id, e.payload_json, e.occurred_at_ns
		FROM notification_digest_items i
		JOIN notification_events e ON e.id = i.event_id
		WHERE i.channel = ? AND i.destination_key = ? AND i.digest_event_id IS NULL
		ORDER BY i.id`), channel, destinationKey)
	if err != nil {
		return "", 0, fmt.Errorf("read notification digest items: %w", err)
	}
	var items []digestItem
	for rows.Next() {
		var item digestItem
		var occurredAt int64
		if err := rows.Scan(&item.id, &item.jobName, &item.eventType, &item.status, &item.taskName, &item.runID, &item.payloadJSON, &occurredAt); err != nil {
			rows.Close()
			return "", 0, fmt.Errorf("scan notification digest item: %w", err)
		}
		item.occurredAt = time.Unix(0, occurredAt).UTC()
		if item.occurredAt.Before(since) {
			continue
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", 0, err
	}
	if err := rows.Close(); err != nil {
		return "", 0, err
	}
	var shown []digestItem
	if includeTasks {
		shown = items
	} else {
		for _, item := range items {
			if item.taskName == "" {
				shown = append(shown, item)
			}
		}
	}
	if len(shown) == 0 && !allowEmpty {
		return "", 0, nil
	}
	now = now.UTC()
	eventKey := "digest-empty:" + strconv.FormatInt(now.UnixNano(), 10)
	if len(items) > 0 {
		eventKey = "digest:" + strconv.FormatInt(items[0].id, 10) + ":" + strconv.FormatInt(now.UnixNano(), 10)
	}
	problems := 0
	count := 0
	jobs := map[string]bool{}
	runs := map[string]bool{}
	hostSeen := map[string]bool{}
	var hosts []string
	usage := map[string]*digestRunUsage{}
	var usageOrder []string
	for _, item := range shown {
		if item.status == StatusFailed || item.status == StatusTimedOut {
			problems++
		}
		if !strings.HasSuffix(item.eventType, ".started") {
			count++
		}
		var hostMeta struct {
			Host string `json:"host"`
		}
		_ = json.Unmarshal([]byte(item.payloadJSON), &hostMeta)
		if hostMeta.Host != "" && !hostSeen[hostMeta.Host] {
			hostSeen[hostMeta.Host] = true
			hosts = append(hosts, hostMeta.Host)
		}
		if item.jobName != "" {
			jobs[item.jobName] = true
		}
		if item.runID != "" {
			runs[item.runID] = true
		}
		if item.jobName == "" || item.taskName != "" || item.eventType == EventRunStarted {
			continue
		}
		u := usage[item.jobName]
		if u == nil {
			u = &digestRunUsage{}
			usage[item.jobName] = u
			usageOrder = append(usageOrder, item.jobName)
		}
		u.runs++
		var runPayload struct {
			DurationSecs int64 `json:"duration_secs"`
			SizeBytes    int64 `json:"size_bytes"`
		}
		if json.Unmarshal([]byte(item.payloadJSON), &runPayload) == nil {
			if runPayload.DurationSecs > 0 {
				u.durationSecs += runPayload.DurationSecs
			}
			if runPayload.SizeBytes > 0 && (u.sizeBytes == 0 || !item.occurredAt.Before(u.sizeAt)) {
				u.sizeBytes = runPayload.SizeBytes
				u.sizeAt = item.occurredAt
			}
		}
	}
	if summary == "" {
		if len(shown) == 0 {
			summary = "No notification events in this window."
		} else {
			summary = digestSummary(shown)
		}
	}
	payloadMap := map[string]any{
		"message": summary, "count": count, "problems": problems,
		"jobs": len(jobs), "runs": len(runs),
		"job_stats": digestJobStats(usage, usageOrder),
		"since":     since.UTC().Format(time.RFC3339), "until": now.UTC().Format(time.RFC3339),
	}
	if len(hosts) > 0 {
		payloadMap["hosts"] = strings.Join(hosts, ", ")
	} else if host, err := os.Hostname(); err == nil && host != "" {
		payloadMap["hosts"] = host
	}
	if len(customSummary) > 0 && customSummary[0] {
		payloadMap["custom_summary"] = true
	}
	payload, err := json.Marshal(payloadMap)
	if err != nil {
		return "", 0, fmt.Errorf("encode notification digest: %w", err)
	}
	_, err = tx.ExecContext(ctx, rebind(s.dialect, `INSERT INTO notification_events
		(event_key, event_type, severity, job_name, status, payload_json, occurred_at_ns, created_at_ns)
		VALUES (?, 'notification.digest', 'info', 'notification-digest', 'digest', ?, ?, ?)
		ON CONFLICT (event_key) DO NOTHING`), eventKey, string(payload), now.UnixNano(), now.UnixNano())
	if err != nil {
		return "", 0, fmt.Errorf("record notification digest event: %w", err)
	}
	var eventID int64
	if err := tx.QueryRowContext(ctx, rebind(s.dialect, `SELECT id FROM notification_events WHERE event_key = ?`), eventKey).Scan(&eventID); err != nil {
		return "", 0, fmt.Errorf("read notification digest event: %w", err)
	}
	_, err = tx.ExecContext(ctx, rebind(s.dialect, `INSERT INTO notification_decisions
		(event_id, channel, destination_key, decision, reason, occurred_at_ns)
		VALUES (?, ?, ?, 'selected', '', ?)
		ON CONFLICT (event_id, channel, destination_key) DO NOTHING`), eventID, channel, destinationKey, now.UnixNano())
	if err != nil {
		return "", 0, fmt.Errorf("record notification digest decision: %w", err)
	}
	_, err = tx.ExecContext(ctx, rebind(s.dialect, `INSERT INTO notification_outbox
		(event_id, channel, destination_key, status, attempt_count, next_attempt_at_ns, dedupe_key, created_at_ns)
		VALUES (?, ?, ?, 'queued', 0, ?, ?, ?)
		ON CONFLICT (event_id, channel, destination_key, dedupe_key) DO NOTHING`),
		eventID, channel, destinationKey, now.UnixNano(), eventKey+":"+destinationKey, now.UnixNano())
	if err != nil {
		return "", 0, fmt.Errorf("enqueue notification digest: %w", err)
	}
	_, err = tx.ExecContext(ctx, rebind(s.dialect, `UPDATE notification_decisions
		SET reason = CASE WHEN e.occurred_at_ns >= ? THEN 'digested' ELSE 'superseded' END
		FROM notification_events e
		WHERE notification_decisions.event_id = e.id
		AND notification_decisions.channel = ? AND notification_decisions.destination_key = ?
		AND notification_decisions.event_id IN (SELECT event_id FROM notification_digest_items WHERE channel = ? AND destination_key = ? AND digest_event_id IS NULL)`),
		since.UTC().UnixNano(), channel, destinationKey, channel, destinationKey)
	if err != nil {
		return "", 0, fmt.Errorf("update notification digest decisions: %w", err)
	}
	_, err = tx.ExecContext(ctx, rebind(s.dialect, `UPDATE notification_digest_items
		SET digest_event_id = ? WHERE channel = ? AND destination_key = ? AND digest_event_id IS NULL`),
		eventID, channel, destinationKey)
	if err != nil {
		return "", 0, fmt.Errorf("close notification digest batch: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", 0, fmt.Errorf("commit notification digest batch: %w", err)
	}
	return eventKey, len(items), nil
}

type digestRunUsage struct {
	runs         int
	durationSecs int64
	sizeBytes    int64
	sizeAt       time.Time
}

func digestJobStats(usage map[string]*digestRunUsage, order []string) []map[string]any {
	out := make([]map[string]any, 0, len(order))
	for _, name := range order {
		u := usage[name]
		if u == nil || u.runs == 0 {
			continue
		}
		out = append(out, map[string]any{
			"job": name, "runs": u.runs,
			"duration_secs": u.durationSecs, "size_bytes": u.sizeBytes,
		})
	}
	return out
}

func digestSummary(items []digestItem) string {
	type taskState struct {
		status   string
		detail   string
		name     string
		database string
	}
	type jobStat struct {
		order     int
		name      string
		host      string
		runs      int
		runOK     int
		runFail   int
		runMsg    string
		runFailID string
		tasks     map[string]taskState
		taskOrder []string
		first     time.Time
		last      time.Time
	}
	type opStat struct {
		op       string
		job      string
		host     string
		ok, fail int
		first    time.Time
		last     time.Time
		failMsg  string
	}
	jobs := map[string]*jobStat{}
	var order []string
	ops := map[string]*opStat{}
	var opsOrder []string
	for _, item := range items {
		var payload struct {
			Category string `json:"category"`
			Message  string `json:"message"`
			Host     string `json:"host"`
			Database string `json:"database"`
		}
		_ = json.Unmarshal([]byte(item.payloadJSON), &payload)
		if op, status, isOp := digestOperation(item.eventType); isOp {
			key := op + "\x00" + item.jobName + "\x00" + payload.Host
			st := ops[key]
			if st == nil {
				st = &opStat{op: op, job: item.jobName, host: payload.Host}
				ops[key] = st
				opsOrder = append(opsOrder, key)
			}
			if st.first.IsZero() || item.occurredAt.Before(st.first) {
				st.first = item.occurredAt
			}
			if item.occurredAt.After(st.last) {
				st.last = item.occurredAt
			}
			switch status {
			case StatusSucceeded:
				st.ok++
			case StatusFailed:
				st.fail++
				if st.failMsg == "" {
					st.failMsg = payload.Message
				}
			}
			continue
		}
		key := item.jobName + "\x00" + payload.Host
		st := jobs[key]
		if st == nil {
			st = &jobStat{name: item.jobName, host: payload.Host, tasks: map[string]taskState{}}
			jobs[key] = st
			order = append(order, key)
		}
		if st.first.IsZero() || item.occurredAt.Before(st.first) {
			st.first = item.occurredAt
		}
		if item.occurredAt.After(st.last) {
			st.last = item.occurredAt
		}
		if item.taskName == "" {
			if item.eventType == EventRunStarted {
				continue
			}
			st.runs++
			if item.status == StatusSucceeded {
				st.runOK++
			} else {
				st.runFail++
				if st.runFailID == "" {
					st.runFailID = item.runID
				}
				if st.runMsg == "" {
					st.runMsg = payload.Message
					if st.runMsg == "" {
						st.runMsg = payload.Category
					}
				}
			}
			continue
		}
		detail := payload.Message
		if detail == "" {
			detail = payload.Category
		}
		taskKey := item.runID + "\x00" + item.taskName + "\x00" + payload.Database
		if _, seen := st.tasks[taskKey]; !seen {
			st.taskOrder = append(st.taskOrder, taskKey)
		}
		if item.status == StatusSucceeded || item.status == StatusFailed {
			st.tasks[taskKey] = taskState{name: item.taskName, database: payload.Database, status: item.status, detail: detail}
		} else if _, ok := st.tasks[taskKey]; !ok {
			st.tasks[taskKey] = taskState{name: item.taskName, database: payload.Database, status: item.status}
		}
	}
	formatRange := func(first, last time.Time) string {
		if first.IsZero() {
			return ""
		}
		first, last = first.Local(), last.Local()
		if last.IsZero() || last.Truncate(time.Second).Equal(first.Truncate(time.Second)) {
			return first.Format("2006-01-02 15:04:05 MST")
		}
		if last.Sub(first) < time.Minute {
			return first.Format("2006-01-02 15:04:05") + "-" + last.Format("15:04:05 MST")
		}
		if first.Format("2006-01-02") == last.Format("2006-01-02") {
			return first.Format("2006-01-02 15:04") + "-" + last.Format("15:04 MST")
		}
		return first.Format("2006-01-02 15:04 MST") + " - " + last.Format("2006-01-02 15:04 MST")
	}
	var lines []string
	for _, name := range order {
		st := jobs[name]
		parts := []string{}
		if st.runs > 0 {
			if st.runFail == 0 {
				parts = append(parts, fmt.Sprintf("%d run%s succeeded", st.runs, pluralS(st.runs)))
			} else {
				parts = append(parts, fmt.Sprintf("%d run%s failed", st.runs, pluralS(st.runs)))
			}
		}
		succeeded, failed := 0, 0
		var databases []string
		seenDB := map[string]bool{}
		for _, task := range st.taskOrder {
			ts := st.tasks[task]
			if ts.database != "" && !seenDB[ts.database] {
				seenDB[ts.database] = true
				databases = append(databases, ts.database)
			}
			switch ts.status {
			case StatusSucceeded:
				succeeded++
			case StatusFailed:
				failed++
			}
		}
		if succeeded+failed > 0 {
			summary := fmt.Sprintf("%d task%s succeeded", succeeded, pluralS(succeeded))
			if failed > 0 {
				summary = fmt.Sprintf("%d task%s failed, %d succeeded", failed, pluralS(failed), succeeded)
			}
			if len(databases) > 1 {
				summary += " over " + digestDatabaseList(databases)
			}
			parts = append(parts, summary)
		}
		if len(parts) == 0 {
			continue
		}
		line := digestLabel(st.name, st.host) + ": " + strings.Join(parts, "; ")
		if r := formatRange(st.first, st.last); r != "" {
			line += " (" + r + ")"
		}
		lines = append(lines, line)
		if st.runMsg != "" && st.runFail > 0 {
			failedLine := "  failed: " + oneLine(st.runMsg)
			if st.runFailID != "" {
				failedLine += " (run " + st.runFailID + ")"
			}
			lines = append(lines, failedLine)
		}
		shown := 0
		for _, task := range st.taskOrder {
			ts := st.tasks[task]
			if ts.status != StatusFailed || ts.detail == "" || shown >= 3 {
				continue
			}
			lines = append(lines, "  failed: "+ts.name+" - "+oneLine(ts.detail))
			shown++
		}
		if failed > shown {
			lines = append(lines, fmt.Sprintf("  ... and %d more failed tasks", failed-shown))
		}
	}
	for _, key := range opsOrder {
		st := ops[key]
		var parts []string
		if st.ok > 0 {
			parts = append(parts, fmt.Sprintf("%d succeeded", st.ok))
		}
		if st.fail > 0 {
			parts = append(parts, fmt.Sprintf("%d failed", st.fail))
		}
		if len(parts) == 0 {
			continue
		}
		jobName := st.job
		if jobName == "" {
			jobName = "(manual)"
		}
		line := st.op + " " + digestLabel(jobName, st.host) + ": " + strings.Join(parts, ", ")
		if r := formatRange(st.first, st.last); r != "" {
			line += " (" + r + ")"
		}
		lines = append(lines, line)
		if st.failMsg != "" {
			lines = append(lines, "  failed: "+oneLine(st.failMsg))
		}
	}
	return strings.Join(lines, "\n")
}

func SummarizeDigest(events []DigestEvent) string {
	items := make([]digestItem, 0, len(events))
	for _, event := range events {
		items = append(items, digestItem{
			jobName: event.JobName, eventType: event.EventType, status: event.Status,
			taskName: event.TaskName, runID: event.RunID, payloadJSON: event.PayloadJSON, occurredAt: event.OccurredAt,
		})
	}
	return digestSummary(items)
}

func digestOperation(eventType string) (string, string, bool) {
	op, status, ok := strings.Cut(eventType, ".")
	if !ok || op == "" || status == "" {
		return "", "", false
	}
	switch op {
	case "run", "task", "artifact", "notification":
		return "", "", false
	}
	return op, status, true
}

func digestDatabaseList(databases []string) string {
	const maxShown = 6
	shown := databases
	if len(shown) > maxShown {
		shown = shown[:maxShown]
	}
	list := fmt.Sprintf("%d databases (%s", len(databases), strings.Join(shown, ", "))
	if len(databases) > len(shown) {
		list += fmt.Sprintf(", +%d more", len(databases)-len(shown))
	}
	return list + ")"
}

func digestLabel(name, host string) string {
	if host == "" {
		return name
	}
	return name + " @ " + host
}

func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func oneLine(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
}

func (s *Store) CountSentNotifications(ctx context.Context, channel, destinationKey string, since time.Time) (int, error) {
	var count int
	err := s.queryRow(ctx, `SELECT COUNT(1)
		FROM notification_decisions d
		JOIN notification_events e ON e.id = d.event_id
		JOIN notification_outbox o ON o.event_id = d.event_id AND o.channel = d.channel AND o.destination_key = d.destination_key
		WHERE d.decision = 'selected' AND o.status = 'sent'
		AND d.channel = ? AND d.destination_key = ? AND e.occurred_at_ns >= ?`,
		channel, destinationKey, since.UTC().UnixNano()).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count sent notifications: %w", err)
	}
	return count, nil
}

func (s *Store) LastSentNotification(ctx context.Context, channel, destinationKey, jobName string, since time.Time) (string, string, bool, error) {
	query := `SELECT e.event_type, e.status
		FROM notification_decisions d
		JOIN notification_events e ON e.id = d.event_id
		JOIN notification_outbox o ON o.event_id = d.event_id AND o.channel = d.channel AND o.destination_key = d.destination_key
		WHERE d.decision = 'selected' AND o.status = 'sent'
		AND d.channel = ? AND d.destination_key = ? AND e.occurred_at_ns >= ?`
	args := []any{channel, destinationKey, since.UTC().UnixNano()}
	if jobName != "" {
		query += ` AND e.job_name = ?`
		args = append(args, jobName)
	}
	query += ` ORDER BY e.occurred_at_ns DESC LIMIT 1`
	var eventType, status string
	err := s.queryRow(ctx, query, args...).Scan(&eventType, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("query last sent notification: %w", err)
	}
	return eventType, status, true, nil
}

func (s *Store) RetryNotification(ctx context.Context, notificationID int64, now time.Time) error {
	result, err := s.exec(ctx, `UPDATE notification_outbox
		SET status = 'queued', next_attempt_at_ns = ?, last_error = ''
		WHERE id = ? AND status IN ('failed', 'dead')`, now.UTC().UnixNano(), notificationID)
	if err != nil {
		return fmt.Errorf("retry notification: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read notification retry result: %w", err)
	}
	if count == 0 {
		return ErrRunState
	}
	return nil
}

func (s *Store) ReplayNotificationEvent(ctx context.Context, eventKey string, now time.Time) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin notification replay: %w", err)
	}
	defer tx.Rollback()
	var event journalNotificationEvent
	err = tx.QueryRowContext(ctx, rebind(s.dialect, `SELECT run_id, event_type, severity, job_name, engine, status,
		task_id, task_seq, task_kind, task_name, payload_json, occurred_at_ns
		FROM notification_events WHERE event_key = ?`), eventKey).Scan(
		&event.runID, &event.eventType, &event.severity, &event.jobName, &event.engine, &event.status,
		&event.taskID, &event.taskSeq, &event.taskKind, &event.taskName, &event.payloadJSON, &event.occurredAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("notification event %q not found", eventKey)
	}
	if err != nil {
		return "", fmt.Errorf("read notification event: %w", err)
	}
	now = now.UTC()
	replayKey := "replay:" + eventKey + ":" + strconv.FormatInt(now.UnixNano(), 10)
	_, err = tx.ExecContext(ctx, rebind(s.dialect, `INSERT INTO notification_events
		(event_key, run_id, event_type, severity, job_name, engine, status,
		 task_id, task_seq, task_kind, task_name, payload_json, occurred_at_ns, created_at_ns)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		replayKey, event.runID, event.eventType, event.severity, event.jobName, event.engine, event.status,
		event.taskID, event.taskSeq, event.taskKind, event.taskName, event.payloadJSON, now.UnixNano(), now.UnixNano())
	if err != nil {
		return "", fmt.Errorf("record replayed notification event: %w", err)
	}
	var replayEventID int64
	if err := tx.QueryRowContext(ctx, rebind(s.dialect, `SELECT id FROM notification_events WHERE event_key = ?`), replayKey).Scan(&replayEventID); err != nil {
		return "", fmt.Errorf("read replayed notification event: %w", err)
	}
	rows, err := tx.QueryContext(ctx, rebind(s.dialect, `SELECT channel, destination_key
		FROM notification_decisions WHERE event_id = (SELECT id FROM notification_events WHERE event_key = ?) AND decision = 'selected'
		ORDER BY id`), eventKey)
	if err != nil {
		return "", fmt.Errorf("list notification replay destinations: %w", err)
	}
	type destination struct {
		channel string
		key     string
	}
	var destinations []destination
	for rows.Next() {
		var item destination
		if err := rows.Scan(&item.channel, &item.key); err != nil {
			rows.Close()
			return "", fmt.Errorf("scan notification replay destination: %w", err)
		}
		destinations = append(destinations, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", err
	}
	if err := rows.Close(); err != nil {
		return "", err
	}
	for _, item := range destinations {
		if _, err := tx.ExecContext(ctx, rebind(s.dialect, `INSERT INTO notification_decisions
			(event_id, channel, destination_key, decision, reason, occurred_at_ns)
			VALUES (?, ?, ?, 'selected', '', ?)`), replayEventID, item.channel, item.key, now.UnixNano()); err != nil {
			return "", fmt.Errorf("record notification replay decision: %w", err)
		}
		dedupeKey := replayKey + ":" + item.key
		if _, err := tx.ExecContext(ctx, rebind(s.dialect, `INSERT INTO notification_outbox
			(event_id, channel, destination_key, status, attempt_count, next_attempt_at_ns, dedupe_key, created_at_ns)
			VALUES (?, ?, ?, 'queued', 0, ?, ?, ?)`), replayEventID, item.channel, item.key, now.UnixNano(), dedupeKey, now.UnixNano()); err != nil {
			return "", fmt.Errorf("enqueue notification replay: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit notification replay: %w", err)
	}
	return replayKey, nil
}

type journalNotificationEvent struct {
	runID       sql.NullString
	eventType   string
	severity    string
	jobName     string
	engine      string
	status      string
	taskID      string
	taskSeq     int
	taskKind    string
	taskName    string
	payloadJSON string
	occurredAt  int64
}

func (s *Store) StartNotificationAttempt(ctx context.Context, notificationID int64) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin notification attempt: %w", err)
	}
	defer tx.Rollback()
	var attempt int
	err = tx.QueryRowContext(ctx, rebind(s.dialect, `UPDATE notification_outbox
		SET status = 'sending', attempt_count = attempt_count + 1
		WHERE id = ? AND status IN ('queued', 'failed') RETURNING attempt_count`), notificationID).Scan(&attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrRunState
	}
	if err != nil {
		return 0, fmt.Errorf("start notification attempt: %w", err)
	}
	_, err = tx.ExecContext(ctx, rebind(s.dialect, `INSERT INTO notification_attempts
		(outbox_id, attempt, status, error_message, duration_ms, occurred_at_ns)
		VALUES (?, ?, 'sending', '', 0, ?)`), notificationID, attempt, time.Now().UTC().UnixNano())
	if err != nil {
		return 0, fmt.Errorf("record notification attempt start: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit notification attempt start: %w", err)
	}
	return attempt, nil
}

func (s *Store) FinishNotificationAttempt(ctx context.Context, notificationID int64, attempt int, status, message string, duration time.Duration, nextAttemptAt time.Time) error {
	if status != "sent" && status != "failed" && status != "dead" {
		return fmt.Errorf("invalid notification delivery status %q", status)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin finish notification attempt: %w", err)
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	if status == "sent" {
		_, err = tx.ExecContext(ctx, rebind(s.dialect, `UPDATE notification_outbox
			SET status = 'sent', last_error = '', sent_at_ns = ? WHERE id = ?`), now.UnixNano(), notificationID)
	} else {
		if nextAttemptAt.IsZero() {
			nextAttemptAt = now
		}
		_, err = tx.ExecContext(ctx, rebind(s.dialect, `UPDATE notification_outbox
			SET status = ?, last_error = ?, next_attempt_at_ns = ? WHERE id = ?`),
			status, message, nextAttemptAt.UTC().UnixNano(), notificationID)
	}
	if err != nil {
		return fmt.Errorf("finish notification attempt: %w", err)
	}
	if status == "sent" {
		_, err = tx.ExecContext(ctx, rebind(s.dialect, `UPDATE notification_digest_state
			SET last_sent_at_ns = ?
			WHERE channel = (SELECT channel FROM notification_outbox WHERE id = ?)
			AND destination_key = (SELECT destination_key FROM notification_outbox WHERE id = ?)`), now.UnixNano(), notificationID, notificationID)
		if err != nil {
			return fmt.Errorf("update notification digest send state: %w", err)
		}
	}
	_, err = tx.ExecContext(ctx, rebind(s.dialect, `UPDATE notification_attempts
		SET status = ?, error_message = ?, duration_ms = ?, occurred_at_ns = ?
		WHERE outbox_id = ? AND attempt = ?`),
		status, message, duration.Milliseconds(), now.UnixNano(), notificationID, attempt)
	if err != nil {
		return fmt.Errorf("record notification attempt: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit finish notification attempt: %w", err)
	}
	return nil
}

func (s *Store) RecoverStaleNotifications(ctx context.Context, staleBefore time.Time, maxAttempts int) (int, error) {
	return s.recoverStaleNotifications(ctx, staleBefore, maxAttempts, "", nil)
}

func (s *Store) RecoverStaleNotificationsWithPolicy(ctx context.Context, staleBefore time.Time, maxAttempts int, policy func(string) (time.Time, int)) (int, error) {
	return s.recoverStaleNotifications(ctx, staleBefore, maxAttempts, "", policy)
}

func (s *Store) RecoverStaleNotificationsForJob(ctx context.Context, jobName string, staleBefore time.Time, maxAttempts int) (int, error) {
	return s.recoverStaleNotifications(ctx, staleBefore, maxAttempts, jobName, nil)
}

func (s *Store) recoverStaleNotifications(ctx context.Context, staleBefore time.Time, maxAttempts int, jobFilter string, policy func(string) (time.Time, int)) (int, error) {
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	rows, err := s.query(ctx, `SELECT o.id, o.attempt_count, e.job_name, a.occurred_at_ns
		FROM notification_outbox o
		JOIN notification_events e ON e.id = o.event_id
		LEFT JOIN notification_attempts a ON a.outbox_id = o.id AND a.attempt = o.attempt_count
		WHERE o.status = 'sending' AND (? = '' OR e.job_name = ?)`, jobFilter, jobFilter)
	if err != nil {
		return 0, fmt.Errorf("list stale notifications: %w", err)
	}
	type staleNotification struct {
		id      int64
		attempt int
		jobName string
	}
	var stale []staleNotification
	for rows.Next() {
		var item staleNotification
		var occurredAt sql.NullInt64
		if err := rows.Scan(&item.id, &item.attempt, &item.jobName, &occurredAt); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan stale notification: %w", err)
		}
		itemStaleBefore := staleBefore
		if policy != nil {
			if configuredBefore, _ := policy(item.jobName); !configuredBefore.IsZero() {
				itemStaleBefore = configuredBefore
			}
		}
		if occurredAt.Valid && occurredAt.Int64 > itemStaleBefore.UnixNano() {
			continue
		}
		stale = append(stale, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin stale notification recovery: %w", err)
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	const message = "delivery interrupted before completion"
	for _, item := range stale {
		status := "failed"
		nextAttemptAt := now.UnixNano()
		itemMaxAttempts := maxAttempts
		if policy != nil {
			if _, configured := policy(item.jobName); configured > 0 {
				itemMaxAttempts = configured
			}
		}
		if item.attempt >= itemMaxAttempts {
			status = "dead"
			nextAttemptAt = 0
		}
		if _, err := tx.ExecContext(ctx, rebind(s.dialect, `UPDATE notification_outbox
			SET status = ?, last_error = ?, next_attempt_at_ns = ? WHERE id = ? AND status = 'sending'`),
			status, message, nextAttemptAt, item.id); err != nil {
			return 0, fmt.Errorf("recover stale notification: %w", err)
		}
		if _, err := tx.ExecContext(ctx, rebind(s.dialect, `UPDATE notification_attempts
			SET status = 'interrupted', error_message = ?, occurred_at_ns = ?
			WHERE outbox_id = ? AND attempt = ?`), message, now.UnixNano(), item.id, item.attempt); err != nil {
			return 0, fmt.Errorf("record interrupted notification attempt: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit stale notification recovery: %w", err)
	}
	return len(stale), nil
}
