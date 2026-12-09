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
	"strings"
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
