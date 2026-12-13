// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/license"
	"github.com/nfrastack/db-backup/internal/log"
	"github.com/nfrastack/db-backup/internal/scheduler/runner"
)

type historyFilter = journal.HistoryFilter

func applyDerivedJournalRetention(cfg *config.Config) {
	if cfg == nil {
		return
	}
	if cfg.Journal != nil && cfg.Journal.Retention != nil {
		return
	}
	if d := config.MaxJobWithin(cfg.Jobs); d > 0 {
		journal.SetTraceRetention(d)
	}
}

func stringFields(fields []any) map[string]string {
	flat := make(map[string]string, len(fields)/2)
	for i := 0; i+1 < len(fields); i += 2 {
		if k, ok := fields[i].(string); ok {
			flat[k] = fmt.Sprintf("%v", fields[i+1])
		}
	}
	return flat
}

func logField(fields []any, key string) string {
	for i := 0; i+1 < len(fields); i += 2 {
		k, ok := fields[i].(string)
		if !ok || k != key {
			continue
		}
		if s, ok := fields[i+1].(string); ok {
			return s
		}
		return fmt.Sprintf("%v", fields[i+1])
	}
	return ""
}

func recordJournalLog(level log.Level, action, msg string, fields []any) {
	if globalJournalConfig.Disabled {
		return
	}
	for i := 0; i+1 < len(fields); i += 2 {
		if k, ok := fields[i].(string); ok && k == "journal" {
			if skip, ok := fields[i+1].(bool); ok && !skip {
				return
			}
			break
		}
	}
	runID := logField(fields, "run_id")
	if runID == "" {
		return
	}
	floor := runner.CaptureFloorForJob(logField(fields, "job"))
	if floor == log.LevelNone {
		return
	}
	entry := journal.BufferedLog{
		OccurredAt: time.Now().UTC(),
		Level:      strings.ToLower(level.String()),
		Action:     action,
		Message:    msg,
		Fields:     stringFields(fields),
	}
	if level < floor {
		if !license.Community() {
			journal.BufferRunLog(runID, entry)
		}
		return
	}
	store, err := journal.OpenConfig(globalJournalConfig)
	if err != nil {
		return
	}
	defer store.Close()
	_ = store.AppendEvent(context.Background(), runID, "log", "logger", entry.OccurredAt,
		map[string]any{"level": entry.Level, "action": entry.Action, "message": entry.Message, "fields": entry.Fields})
}

func recordJournalTask(event runner.TaskEvent) {
	if globalJournalConfig.Disabled {
		return
	}
	store, err := journal.OpenConfig(globalJournalConfig)
	if err != nil {
		log.Warn("backup", "execution journal task open failed", "error", err.Error())
		return
	}
	defer store.Close()
	ctx := context.Background()
	switch event.Action {
	case "create":
		err = store.CreateTask(ctx, journal.Task{
			RunID: event.RunID, TaskID: event.TaskID, TaskSeq: event.TaskSeq,
			Phase: event.Phase, Name: event.Name, Attempt: event.Attempt,
			QueuedAt: event.OccurredAt, MetricsJSON: event.MetricsJSON,
		})
	case "start":
		err = store.StartTask(ctx, event.RunID, event.TaskID, event.OccurredAt)
	case "finish":
		err = store.FinishTask(ctx, event.RunID, event.TaskID, event.Status,
			event.ErrorCategory, event.ErrorMessage, event.OccurredAt)
	case "progress":
		err = store.AppendEvent(ctx, event.RunID, "task_progress", "runner", event.OccurredAt,
			map[string]any{"task_id": event.TaskID, "task_seq": event.TaskSeq, "message": event.Message})
	default:
		return
	}
	if err != nil {
		log.Warn("backup", "execution journal task update failed", "task_id", event.TaskID, "error", err.Error())
	}
}

func recordJournalArtifact(event runner.ArtifactEvent) {
	if globalJournalConfig.Disabled {
		return
	}
	if event.Sidecar == nil || len(event.SidecarData) == 0 {
		return
	}
	store, err := journal.OpenConfig(globalJournalConfig)
	if err != nil {
		log.Warn("backup", "execution journal artifact open failed", "error", err.Error())
		return
	}
	defer store.Close()
	checksums, err := json.Marshal(event.Sidecar.Checksums)
	if err != nil {
		return
	}
	algorithm, compressed, uncompressed := "", "", ""
	for key, digest := range event.Sidecar.Checksums {
		switch {
		case strings.HasPrefix(key, "compressed_"):
			algorithm = strings.TrimPrefix(key, "compressed_")
			compressed = digest
		case strings.HasPrefix(key, "uncompressed_"):
			uncompressed = digest
		}
	}
	sum := sha256.Sum256(event.SidecarData)
	artifact := journal.Artifact{
		RunID: event.RunID, StorageKey: event.StorageKey, ArtifactPath: event.ArtifactPath,
		SidecarPath: event.ArtifactPath + ".json", SidecarSchemaVersion: event.Sidecar.SchemaVersion,
		SidecarHash: hex.EncodeToString(sum[:]), SidecarJSON: string(event.SidecarData),
		Status: event.Status, ErrorCategory: event.ErrorCategory, ErrorMessage: event.ErrorMessage,
		DatabaseName: event.Sidecar.DB, SourceHost: event.Sidecar.Host, Strategy: event.Sidecar.Strategy,
		BaseArtifact: event.Sidecar.Base, ChainDepth: event.Sidecar.ChainDepth,
		RawSize: event.Sidecar.RawSize, StoredSize: event.Sidecar.Size, Compression: event.Sidecar.Compress,
		ChecksumsJSON: string(checksums), ChecksumAlgorithm: algorithm,
		CompressedChecksum: compressed, UncompressedChecksum: uncompressed,
		DurationMS: event.Sidecar.DurationMs,
	}
	if event.Sidecar.Encryption != nil {
		artifact.EncryptionType = event.Sidecar.Encryption.Type
	}
	if event.Sidecar.Server != nil {
		artifact.ServerEngine = event.Sidecar.Server.Engine
		artifact.ServerVersion = event.Sidecar.Server.Version
		artifact.ServerArch = event.Sidecar.Server.Arch
	}
	if event.Sidecar.Tool != nil {
		artifact.ToolVersion = event.Sidecar.Tool.Version
		artifact.ToolEdition = event.Sidecar.Tool.Edition
	}
	if err := store.RecordArtifact(context.Background(), artifact); err != nil {
		log.Warn("backup", "execution journal artifact record failed", "error", err.Error())
	}
}

var journalDateLayouts = []string{
	time.RFC3339,
	"2006-01-02T15:04:05",
	"2006-01-02T15:04",
	"2006-01-02 15:04:05",
	"2006-01-02 15:04",
	"2006-01-02",
	"Jan 2, 2006",
	"Jan 2",
}

func parseJournalDate(s string) (time.Time, error) {
	trimmed := strings.TrimSpace(s)
	switch strings.ToLower(trimmed) {
	case "today":
		now := time.Now()
		return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()), nil
	case "yesterday":
		now := time.Now().AddDate(0, 0, -1)
		return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()), nil
	}
	for _, layout := range journalDateLayouts {
		if t, err := time.ParseInLocation(layout, trimmed, time.Local); err == nil {
			if layout == "Jan 2" {
				now := time.Now()
				candidate := time.Date(now.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
				if candidate.After(now) {
					candidate = candidate.AddDate(-1, 0, 0)
				}
				return candidate, nil
			}
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid date %q: use YYYY-MM-DD, RFC3339, or today/yesterday", s)
}

func resolveHistoryFilter(jobName, status, since, from, to string, limit int) (journal.HistoryFilter, error) {
	if limit < 0 {
		return journal.HistoryFilter{}, fmt.Errorf("--limit cannot be negative")
	}
	if since != "" && (from != "" || to != "") {
		return journal.HistoryFilter{}, fmt.Errorf("--since cannot be combined with --from/--to")
	}
	filter := journal.HistoryFilter{JobName: jobName, Status: status, Limit: limit}
	if since != "" {
		duration, err := time.ParseDuration(since)
		if err != nil || duration <= 0 {
			return journal.HistoryFilter{}, fmt.Errorf("--since must be a positive duration, such as 24h")
		}
		filter.Since = time.Now().UTC().Add(-duration)
	}
	if from != "" {
		t, err := parseJournalDate(from)
		if err != nil {
			return journal.HistoryFilter{}, fmt.Errorf("--from: %v", err)
		}
		filter.Since = t.UTC()
	}
	if to != "" {
		t, err := parseJournalDate(to)
		if err != nil {
			return journal.HistoryFilter{}, fmt.Errorf("--to: %v", err)
		}
		filter.Until = t.UTC()
		if !filter.Since.IsZero() && filter.Until.Before(filter.Since) {
			return journal.HistoryFilter{}, fmt.Errorf("--to must not be before --from")
		}
	}
	return filter, nil
}

func cmdJournal(args []string) int {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "export":
			return cmdExport(args[1:])
		case "support":
			return cmdJournalSupport(args[1:])
		case "digest":
			return cmdJournalDigest(args[1:])
		case "health":
			return cmdJournalHealth(args[1:])
		default:
			return cmdJournalRun(args[0], args[1:])
		}
	}
	return cmdJournalRuns(args)
}

type supportSummary struct {
	ToolVersion   string            `json:"tool_version"`
	RunID         string            `json:"run_id"`
	JobName       string            `json:"job_name"`
	Engine        string            `json:"engine"`
	Trigger       string            `json:"trigger"`
	Status        string            `json:"status"`
	QueuedAt      time.Time         `json:"queued_at"`
	StartedAt     time.Time         `json:"started_at,omitempty"`
	FinishedAt    time.Time         `json:"finished_at,omitempty"`
	ErrorCategory string            `json:"error_category,omitempty"`
	Tasks         []supportTask     `json:"tasks"`
	Artifacts     []supportArtifact `json:"artifacts"`
}

type supportTask struct {
	Sequence      int    `json:"sequence"`
	TaskID        string `json:"task_id"`
	Status        string `json:"status"`
	DurationMS    int64  `json:"duration_ms"`
	ErrorCategory string `json:"error_category,omitempty"`
}

type supportArtifact struct {
	DatabaseName      string `json:"database_name"`
	StorageKey        string `json:"storage_key"`
	Status            string `json:"status"`
	RawSize           int64  `json:"raw_size"`
	StoredSize        int64  `json:"stored_size"`
	ChecksumAlgorithm string `json:"checksum_algorithm,omitempty"`
	ServerVersion     string `json:"server_version,omitempty"`
	DurationMS        int64  `json:"duration_ms"`
}

func cmdJournalSupport(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "ERROR: journal support: run ID required")
		return 1
	}
	runID := args[0]
	fs := flag.NewFlagSet("journal support "+runID, flag.ExitOnError)
	stateDir := fs.String("state-dir", globalJournalDir, "Journal state directory")
	format := fs.String("format", "json", "Output format (json|text)")
	fs.Parse(args[1:])
	if *format != "json" && *format != "text" {
		fmt.Fprintf(os.Stderr, "ERROR: journal support: unsupported format %q\n", *format)
		return 1
	}
	cfg := globalJournalConfig
	cfg.StateDir = *stateDir
	store, err := journal.OpenConfig(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal support: %v\n", err)
		return 1
	}
	defer store.Close()
	ctx := context.Background()
	run, err := store.ResolveRun(ctx, runID)
	if errors.Is(err, sql.ErrNoRows) {
		fmt.Fprintf(os.Stderr, "ERROR: journal support: run %q not found\n", runID)
		return 1
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal support: %v\n", err)
		return 1
	}
	runID = run.ID
	tasks, err := store.TasksForRun(ctx, runID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal support: %v\n", err)
		return 1
	}
	artifacts, err := store.ArtifactsForRun(ctx, runID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal support: %v\n", err)
		return 1
	}
	summary := supportSummary{
		ToolVersion: run.ToolVersion, RunID: run.ID, JobName: run.JobName, Engine: run.Engine,
		Trigger: run.Trigger, Status: run.Status, QueuedAt: run.QueuedAt, StartedAt: run.StartedAt,
		FinishedAt: run.FinishedAt, ErrorCategory: run.ErrorCategory,
		Tasks: []supportTask{}, Artifacts: []supportArtifact{},
	}
	for _, task := range tasks {
		var duration int64
		if !task.StartedAt.IsZero() && !task.FinishedAt.IsZero() {
			duration = task.FinishedAt.Sub(task.StartedAt).Milliseconds()
		}
		summary.Tasks = append(summary.Tasks, supportTask{
			Sequence: task.TaskSeq, TaskID: task.TaskID, Status: task.Status,
			DurationMS: duration, ErrorCategory: task.ErrorCategory,
		})
	}
	for _, artifact := range artifacts {
		summary.Artifacts = append(summary.Artifacts, supportArtifact{
			DatabaseName: artifact.DatabaseName, StorageKey: artifact.StorageKey, Status: artifact.Status,
			RawSize: artifact.RawSize, StoredSize: artifact.StoredSize,
			ChecksumAlgorithm: artifact.ChecksumAlgorithm, ServerVersion: artifact.ServerVersion,
			DurationMS: artifact.DurationMS,
		})
	}
	if *format == "text" {
		fmt.Fprintf(os.Stdout, "Run: %s\nJob: %s\nStatus: %s\nTool: %s\n", run.ID, run.JobName, run.Status, run.ToolVersion)
		printSupportTaskTable(summary.Tasks)
		return 0
	}
	data, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal support: %v\n", err)
		return 1
	}
	fmt.Println(string(data))
	return 0
}

func cmdJournalRuns(args []string) int {
	fs := flag.NewFlagSet("journal", flag.ExitOnError)
	stateDir := fs.String("state-dir", globalJournalDir, "Journal state directory")
	jobName := fs.String("job", "", "Filter by job name")
	status := fs.String("status", "", "Filter by status (supporter)")
	since := fs.String("since", "", "Show runs queued within a duration, such as 24h or 168h (supporter)")
	fromDate := fs.String("from", "", "Show runs queued at or after a date or time, such as 2026-12-01 or 2026-12-01T15:04 (supporter)")
	toDate := fs.String("to", "", "Show runs queued at or before a date or time, such as 2026-12-08 or 2026-12-08T15:04 (supporter)")
	limit := fs.Int("limit", 0, "Maximum runs to return")
	format := fs.String("format", "text", "Output format (text|json)")
	columns := fs.String("columns", "", "Comma-separated columns to show in text output (default all)")
	fs.Parse(args)
	if fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "ERROR: journal: unexpected arguments")
		return 1
	}
	filter, err := resolveHistoryFilter(*jobName, *status, *since, *fromDate, *toDate, *limit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal: %v\n", err)
		return 1
	}
	cfg := globalJournalConfig
	cfg.StateDir = *stateDir
	runs, err := journal.QueryHistory(context.Background(), cfg, filter)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal: %v\n", err)
		return 1
	}
	if runs == nil {
		runs = []journal.Run{}
	}
	if !filter.Since.IsZero() || !filter.Until.IsZero() {
		if store, err := journal.OpenConfig(cfg); err == nil {
			noteJournalWindow(store, filter, "history", "runs", len(runs))
			store.Close()
		}
	}
	if *format == "json" {
		data, err := json.MarshalIndent(runs, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: journal: %v\n", err)
			return 1
		}
		fmt.Println(string(data))
		return 0
	}
	if len(runs) == 0 && (!filter.Since.IsZero() || !filter.Until.IsZero()) {
		fmt.Fprintln(os.Stdout, "No runs in the requested window")
		return 0
	}
	if err := writeRunHistoryText(os.Stdout, runs, *columns); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal: %v\n", err)
		return 1
	}
	return 0
}

func cmdExport(args []string) int {
	what := "runs"
	filtered := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		what = strings.ToLower(args[0])
		filtered = args[1:]
	}
	fs := flag.NewFlagSet("journal export", flag.ExitOnError)
	stateDir := fs.String("state-dir", globalJournalDir, "Journal state directory")
	jobName := fs.String("job", "", "Filter by job name")
	status := fs.String("status", "", "Filter by status (supporter)")
	since := fs.String("since", "", "Show records within a duration, such as 24h or 168h (supporter)")
	fromDate := fs.String("from", "", "Show records at or after a date, such as 2026-12-01 (supporter)")
	toDate := fs.String("to", "", "Show records at or before a date, such as 2026-12-08 (supporter)")
	databaseName := fs.String("database", "", "Filter artifacts by database name")
	storageKey := fs.String("storage", "", "Filter artifacts by storage destination (supporter)")
	runID := fs.String("run", "", "Export events for a run ID")
	typeFilter := fs.String("type", "", "Filter events by type (comma-separated, eg task_failed,run_failed)")
	failedOnly := fs.Bool("failed", false, "Only show failure events")
	limit := fs.Int("limit", 0, "Maximum rows to return")
	format := fs.String("format", "text", "Output format (text|json|csv)")
	output := fs.String("output", "", "Write to a file instead of stdout")
	columns := fs.String("columns", "", "Comma-separated columns to show in text output (default all)")
	fs.Parse(filtered)
	if fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "ERROR: export: unexpected arguments")
		return 1
	}
	if what != "runs" && what != "artifacts" && what != "events" {
		fmt.Fprintf(os.Stderr, "ERROR: export: unknown export target %q (runs|artifacts|events)\n", what)
		return 1
	}
	if what != "runs" && what != "events" && (*fromDate != "" || *toDate != "") {
		fmt.Fprintln(os.Stderr, "ERROR: export: --from/--to only apply to export runs and events")
		return 1
	}
	if what == "runs" && (*databaseName != "" || *storageKey != "" || *runID != "") {
		fmt.Fprintln(os.Stderr, "ERROR: export: --database, --storage, and --run are not valid for export runs")
		return 1
	}
	if what == "events" {
		if *runID != "" && (*since != "" || *fromDate != "" || *toDate != "") {
			fmt.Fprintln(os.Stderr, "ERROR: export: --run cannot be combined with --since/--from/--to")
			return 1
		}
		if *runID == "" && *since == "" && *fromDate == "" && *toDate == "" {
			fmt.Fprintln(os.Stderr, "ERROR: export: exporting events requires --run or a time window (--since, --from/--to)")
			return 1
		}
		if *jobName != "" || *status != "" || *databaseName != "" || *storageKey != "" {
			fmt.Fprintln(os.Stderr, "ERROR: export: event export only supports --run or a time window, with --type, --failed and --limit")
			return 1
		}
	}
	switch strings.ToLower(*format) {
	case "text", "human", "json", "csv":
	default:
		fmt.Fprintf(os.Stderr, "ERROR: export: unsupported format %q\n", *format)
		return 1
	}
	var sinceTime time.Time
	if *since != "" {
		duration, err := time.ParseDuration(*since)
		if err != nil || duration <= 0 {
			fmt.Fprintln(os.Stderr, "ERROR: export: --since must be a positive duration, such as 24h")
			return 1
		}
		sinceTime = time.Now().UTC().Add(-duration)
	}
	cfg := globalJournalConfig
	cfg.StateDir = *stateDir
	writer := io.Writer(os.Stdout)
	if *output != "" && *output != "-" {
		file, err := os.OpenFile(*output, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: export: %v\n", err)
			return 1
		}
		defer file.Close()
		if err := os.Chmod(*output, 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: export: %v\n", err)
			return 1
		}
		writer = file
	}
	var err error
	switch what {
	case "runs":
		filter, filterErr := resolveHistoryFilter(*jobName, *status, *since, *fromDate, *toDate, *limit)
		if filterErr != nil {
			fmt.Fprintf(os.Stderr, "ERROR: export: %v\n", filterErr)
			return 1
		}
		var runs []journal.Run
		runs, err = journal.QueryHistory(context.Background(), cfg, filter)
		if err == nil {
			if noteStore, noteErr := journal.OpenConfig(cfg); noteErr == nil {
				noteJournalWindow(noteStore, filter, "export", "runs", len(runs))
				noteStore.Close()
			}
			err = writeArtifactExportFormat(writer, strings.ToLower(*format), "runs", runs, nil, *columns)
		}
	case "artifacts":
		filter := journal.ArtifactFilter{
			RunID: *runID, JobName: *jobName, DatabaseName: *databaseName, Status: *status,
			StorageKey: *storageKey, Since: sinceTime, Limit: *limit,
		}
		var artifacts []journal.Artifact
		artifacts, err = journal.QueryArtifacts(context.Background(), cfg, filter)
		if err == nil {
			if noteStore, noteErr := journal.OpenConfig(cfg); noteErr == nil {
				noteJournalWindow(noteStore, journal.HistoryFilter{Since: filter.Since}, "export", "artifacts", len(artifacts))
				noteStore.Close()
			}
			err = writeArtifactExportFormat(writer, strings.ToLower(*format), "artifacts", nil, artifacts, *columns)
		}
	case "events":
		eventWindow, filterErr := resolveHistoryFilter("", "", *since, *fromDate, *toDate, *limit)
		if filterErr != nil {
			fmt.Fprintf(os.Stderr, "ERROR: export: %v\n", filterErr)
			return 1
		}
		var eventTypes []string
		if *failedOnly {
			eventTypes = append(eventTypes, journal.FailedEventTypes...)
		}
		for _, eventType := range strings.Split(*typeFilter, ",") {
			if eventType = strings.TrimSpace(eventType); eventType != "" {
				eventTypes = append(eventTypes, eventType)
			}
		}
		var events []journal.Event
		events, err = journal.QueryEventsWindow(context.Background(), cfg, journal.EventFilter{
			RunID: *runID, Since: eventWindow.Since, Until: eventWindow.Until, Types: eventTypes, Limit: *limit,
		})
		if err == nil {
			if noteStore, noteErr := journal.OpenConfig(cfg); noteErr == nil {
				noteJournalWindow(noteStore, eventWindow, "export", "events", len(events))
				noteStore.Close()
			}
			err = writeEventHistory(writer, strings.ToLower(*format), events, *columns)
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: export: %v\n", err)
		return 1
	}
	return 0
}

func writeArtifactExportFormat(writer io.Writer, format, what string, runs []journal.Run, artifacts []journal.Artifact, colspec string) error {
	if what == "runs" {
		switch format {
		case "text", "human":
			return writeRunHistoryText(writer, runs, colspec)
		case "json":
			return writeRunHistoryJSON(writer, runs)
		case "csv":
			return writeRunHistoryCSV(writer, runs)
		}
	}
	switch format {
	case "text", "human":
		return writeArtifactHistoryText(writer, artifacts, colspec)
	case "json":
		return writeArtifactHistoryJSON(writer, artifacts)
	case "csv":
		return writeArtifactHistoryCSV(writer, artifacts)
	}
	return fmt.Errorf("unsupported format %q", format)
}

func displayTime(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	if loc := log.Location(); loc != nil {
		return t.In(loc)
	}
	return t.In(time.Local)
}

type textColumn struct {
	key    string
	header string
	width  int
}

func runListColumns() []textColumn {
	return []textColumn{
		{"id", "RUN ID", 12},
		{"job", "JOB", 20},
		{"engine", "ENGINE", 10},
		{"status", "STATUS", 10},
		{"queued", "QUEUED", 25},
		{"finished", "FINISHED", 25},
		{"error", "ERROR", 0},
	}
}

func runTraceColumns() []textColumn {
	return []textColumn{
		{"seq", "SEQ", 4},
		{"time", "TIME", 35},
		{"event", "EVENT", 18},
		{"actor", "ACTOR", 10},
		{"payload", "PAYLOAD", 0},
	}
}

func runArtifactColumns() []textColumn {
	return []textColumn{
		{"run", "RUN ID", 12},
		{"job", "JOB", 20},
		{"database", "DATABASE", 20},
		{"status", "STATUS", 12},
		{"storage", "STORAGE", 10},
		{"raw", "RAW BYTES", 12},
		{"stored", "STORED", 12},
		{"artifact", "ARTIFACT", 0},
	}
}

func parseColumnsFlag(value string, valid []textColumn) ([]textColumn, error) {
	if strings.TrimSpace(value) == "" {
		return valid, nil
	}
	var want []string
	for _, part := range strings.Split(value, ",") {
		name := strings.ToLower(strings.TrimSpace(part))
		if name == "" {
			continue
		}
		if name == "all" {
			return valid, nil
		}
		want = append(want, name)
	}
	if len(want) == 0 {
		return valid, nil
	}
	byKey := make(map[string]textColumn, len(valid))
	for _, c := range valid {
		byKey[c.key] = c
	}
	var names []string
	for _, c := range valid {
		names = append(names, c.key)
	}
	var cols []textColumn
	seen := make(map[string]bool, len(want))
	for _, name := range want {
		c, ok := byKey[name]
		if !ok {
			return nil, fmt.Errorf("invalid --columns value %q (valid: %s)", name, strings.Join(names, ", "))
		}
		if !seen[name] {
			seen[name] = true
			cols = append(cols, c)
		}
	}
	return cols, nil
}

func textTableFormat(cols []textColumn) string {
	fmts := make([]string, len(cols))
	for i, c := range cols {
		if i == len(cols)-1 {
			fmts[i] = "%s"
		} else {
			fmts[i] = fmt.Sprintf("%%-%ds", c.width)
		}
	}
	return strings.Join(fmts, " ") + "\n"
}

func textTableHeaders(cols []textColumn) []any {
	headers := make([]any, len(cols))
	for i, c := range cols {
		headers[i] = c.header
	}
	return headers
}

func writeRunHistoryText(writer io.Writer, runs []journal.Run, colspec string) error {
	if len(runs) == 0 {
		_, err := fmt.Fprintln(writer, "No job runs found")
		return err
	}
	cols, err := parseColumnsFlag(colspec, runListColumns())
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(writer, textTableFormat(cols), textTableHeaders(cols)...); err != nil {
		return err
	}
	for _, run := range runs {
		finished := "-"
		if !run.FinishedAt.IsZero() {
			finished = displayTime(run.FinishedAt).Format(time.RFC3339)
		}
		values := map[string]string{
			"id":       run.ID,
			"job":      run.JobName,
			"engine":   run.Engine,
			"status":   run.Status,
			"queued":   displayTime(run.QueuedAt).Format(time.RFC3339),
			"finished": finished,
			"error":    run.ErrorCategory,
		}
		row := make([]any, len(cols))
		for i, c := range cols {
			row[i] = values[c.key]
		}
		if _, err := fmt.Fprintf(writer, textTableFormat(cols), row...); err != nil {
			return err
		}
	}
	return nil
}

func writeRunHistoryJSON(writer io.Writer, runs []journal.Run) error {
	data, err := json.MarshalIndent(runs, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(writer, string(data))
	return err
}

func writeRunHistoryCSV(writer io.Writer, runs []journal.Run) error {
	csvWriter := csv.NewWriter(writer)
	if err := csvWriter.Write([]string{
		"run_id", "job_name", "job_revision", "trigger", "engine", "status", "attempt",
		"queued_at", "started_at", "finished_at", "error_category", "error_message",
		"tool_version", "tool_commit", "tool_edition", "execution_mode", "environment", "hostname",
		"instance_id",
	}); err != nil {
		return err
	}
	for _, run := range runs {
		startedAt, finishedAt := "", ""
		if !run.StartedAt.IsZero() {
			startedAt = displayTime(run.StartedAt).Format(time.RFC3339Nano)
		}
		if !run.FinishedAt.IsZero() {
			finishedAt = displayTime(run.FinishedAt).Format(time.RFC3339Nano)
		}
		if err := csvWriter.Write([]string{
			run.ID, run.JobName, run.JobRevision, run.Trigger, run.Engine, run.Status,
			fmt.Sprint(run.Attempt), displayTime(run.QueuedAt).Format(time.RFC3339Nano), startedAt, finishedAt,
			run.ErrorCategory, run.ErrorMessage, run.ToolVersion, run.ToolCommit, run.ToolEdition,
			run.ExecutionMode, run.Environment, run.Hostname, run.InstanceID,
		}); err != nil {
			return err
		}
	}
	csvWriter.Flush()
	return csvWriter.Error()
}

func writeArtifactHistoryText(writer io.Writer, artifacts []journal.Artifact, colspec string) error {
	if len(artifacts) == 0 {
		_, err := fmt.Fprintln(writer, "No artifacts found")
		return err
	}
	cols, err := parseColumnsFlag(colspec, runArtifactColumns())
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(writer, textTableFormat(cols), textTableHeaders(cols)...); err != nil {
		return err
	}
	for _, artifact := range artifacts {
		rawBytes := fmt.Sprint(artifact.RawSize)
		storedBytes := fmt.Sprint(artifact.StoredSize)
		values := map[string]string{
			"run":      artifact.RunID,
			"job":      artifact.JobName,
			"database": artifact.DatabaseName,
			"status":   artifact.Status,
			"storage":  artifact.StorageKey,
			"raw":      rawBytes,
			"stored":   storedBytes,
			"artifact": artifact.ArtifactPath,
		}
		row := make([]any, len(cols))
		for i, c := range cols {
			row[i] = values[c.key]
		}
		if _, err := fmt.Fprintf(writer, textTableFormat(cols), row...); err != nil {
			return err
		}
	}
	return nil
}

func writeArtifactHistoryJSON(writer io.Writer, artifacts []journal.Artifact) error {
	data, err := json.MarshalIndent(artifacts, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(writer, string(data))
	return err
}

func writeArtifactHistoryCSV(writer io.Writer, artifacts []journal.Artifact) error {
	csvWriter := csv.NewWriter(writer)
	if err := csvWriter.Write([]string{
		"run_id", "job_name", "database_name", "source_host", "storage_key", "artifact_path",
		"sidecar_path", "sidecar_schema_version", "sidecar_hash", "status", "error_category", "error_message",
		"strategy", "base_artifact", "chain_depth", "raw_size", "stored_size", "compression", "encryption_type",
		"checksum_algorithm", "compressed_checksum", "uncompressed_checksum",
		"server_engine", "server_version", "server_arch", "duration_ms", "tool_version", "tool_edition", "created_at",
	}); err != nil {
		return err
	}
	for _, artifact := range artifacts {
		if err := csvWriter.Write([]string{
			artifact.RunID, artifact.JobName, artifact.DatabaseName, artifact.SourceHost, artifact.StorageKey,
			artifact.ArtifactPath, artifact.SidecarPath, fmt.Sprint(artifact.SidecarSchemaVersion), artifact.SidecarHash,
			artifact.Status, artifact.ErrorCategory, artifact.ErrorMessage, artifact.Strategy, artifact.BaseArtifact,
			fmt.Sprint(artifact.ChainDepth), fmt.Sprint(artifact.RawSize), fmt.Sprint(artifact.StoredSize),
			artifact.Compression, artifact.EncryptionType, artifact.ChecksumAlgorithm,
			artifact.CompressedChecksum, artifact.UncompressedChecksum, artifact.ServerEngine,
			artifact.ServerVersion, artifact.ServerArch, fmt.Sprint(artifact.DurationMS),
			artifact.ToolVersion, artifact.ToolEdition, displayTime(artifact.CreatedAt).Format(time.RFC3339Nano),
		}); err != nil {
			return err
		}
	}
	csvWriter.Flush()
	return csvWriter.Error()
}

func writeTraceTable(writer io.Writer, events []journal.Event, colspec string) error {
	cols, err := parseColumnsFlag(colspec, runTraceColumns())
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(writer, textTableFormat(cols), textTableHeaders(cols)...); err != nil {
		return err
	}
	for _, event := range events {
		values := map[string]string{
			"seq":     fmt.Sprint(event.Sequence),
			"time":    displayTime(event.OccurredAt).Format(time.RFC3339Nano),
			"event":   event.Type,
			"actor":   event.Actor,
			"payload": event.PayloadJSON,
		}
		row := make([]any, len(cols))
		for i, c := range cols {
			row[i] = values[c.key]
		}
		if _, err := fmt.Fprintf(writer, textTableFormat(cols), row...); err != nil {
			return err
		}
	}
	return nil
}

func writeEventHistory(writer io.Writer, format string, events []journal.Event, colspec string) error {
	switch format {
	case "text", "human":
		if len(events) == 0 {
			_, err := fmt.Fprintln(writer, "No events found")
			return err
		}
		return writeTraceTable(writer, events, colspec)
	case "json":
		data, err := json.MarshalIndent(events, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(writer, string(data))
		return err
	case "csv":
		csvWriter := csv.NewWriter(writer)
		if err := csvWriter.Write([]string{"sequence", "occurred_at", "type", "actor", "instance_id", "payload_json"}); err != nil {
			return err
		}
		for _, event := range events {
			if err := csvWriter.Write([]string{
				fmt.Sprint(event.Sequence), displayTime(event.OccurredAt).Format(time.RFC3339Nano),
				event.Type, event.Actor, event.InstanceID, event.PayloadJSON,
			}); err != nil {
				return err
			}
		}
		csvWriter.Flush()
		return csvWriter.Error()
	default:
		return fmt.Errorf("unsupported format %q", format)
	}
}

type runStatusOutput struct {
	Run       journal.Run        `json:"run"`
	Tasks     []journal.Task     `json:"tasks"`
	Artifacts []journal.Artifact `json:"artifacts"`
	Events    []journal.Event    `json:"events,omitempty"`
}

func splitJournalTaskID(id string) (phase, db string) {
	if i := strings.Index(id, "@"); i >= 0 {
		return id[:i], id[i+1:]
	}
	return id, ""
}

func groupJournalTasks[T any](items []T, taskID func(T) string) (order []string, groups map[string][]T) {
	groups = make(map[string][]T)
	for _, item := range items {
		_, db := splitJournalTaskID(taskID(item))
		if _, ok := groups[db]; !ok {
			order = append(order, db)
		}
		groups[db] = append(groups[db], item)
	}
	return order, groups
}

func journalTaskTableHeader() {
	fmt.Fprintf(os.Stdout, "%-4s %-16s %-12s %-10s %s\n", "SEQ", "TASK", "STATUS", "DURATION", "ERROR")
}

func journalTaskRow(task journal.Task) {
	duration := "-"
	if !task.StartedAt.IsZero() && !task.FinishedAt.IsZero() {
		duration = task.FinishedAt.Sub(task.StartedAt).Round(time.Millisecond).String()
	}
	errorText := task.ErrorCategory
	if task.ErrorMessage != "" {
		if errorText != "" {
			errorText += ": "
		}
		errorText += task.ErrorMessage
	}
	phase, _ := splitJournalTaskID(task.TaskID)
	fmt.Fprintf(os.Stdout, "%02d  %-16s %-12s %-10s %s\n", task.TaskSeq, phase, task.Status, duration, errorText)
}

func printSupportTaskRow(task supportTask) {
	phase, _ := splitJournalTaskID(task.TaskID)
	fmt.Fprintf(os.Stdout, "%02d %-16s %-12s %dms %s\n", task.Sequence, phase, task.Status, task.DurationMS, task.ErrorCategory)
}

func printSupportTaskTable(tasks []supportTask) {
	order, groups := groupJournalTasks(tasks, func(t supportTask) string { return t.TaskID })
	if len(order) == 1 && order[0] == "" {
		for _, task := range tasks {
			printSupportTaskRow(task)
		}
		return
	}
	for _, db := range order {
		label := db
		if label == "" {
			label = "default"
		}
		fmt.Fprintf(os.Stdout, "\n%s:\n", label)
		for _, task := range groups[db] {
			printSupportTaskRow(task)
		}
	}
}

func printJournalTaskTable(tasks []journal.Task) {
	order, groups := groupJournalTasks(tasks, func(t journal.Task) string { return t.TaskID })
	if len(order) == 1 && order[0] == "" {
		journalTaskTableHeader()
		for _, task := range tasks {
			journalTaskRow(task)
		}
		return
	}
	for _, db := range order {
		label := db
		if label == "" {
			label = "default"
		}
		fmt.Fprintf(os.Stdout, "\n%s:\n", label)
		journalTaskTableHeader()
		for _, task := range groups[db] {
			journalTaskRow(task)
		}
	}
}

func cmdJournalRun(runID string, args []string) int {
	fs := flag.NewFlagSet("journal "+runID, flag.ExitOnError)
	stateDir := fs.String("state-dir", globalJournalDir, "Journal state directory")
	format := fs.String("format", "text", "Output format (text|json)")
	trace := fs.Bool("trace", false, "Include the structured event trace")
	traceLimit := fs.Int("trace-limit", 1000, "Maximum trace events")
	columns := fs.String("columns", "", "Comma-separated columns to show in text output (default all)")
	fs.Parse(args)
	cfg := globalJournalConfig
	cfg.StateDir = *stateDir
	store, err := journal.OpenConfig(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal: %v\n", err)
		return 1
	}
	defer store.Close()
	ctx := context.Background()
	run, err := store.ResolveRun(ctx, runID)
	if errors.Is(err, sql.ErrNoRows) {
		fmt.Fprintf(os.Stderr, "ERROR: journal: run %q not found\n", runID)
		return 1
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal: %v\n", err)
		return 1
	}
	runID = run.ID
	if _, err := license.RequireValidLicense(); err != nil {
		recent, err := store.RecentRuns(ctx, "")
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: journal: %v\n", err)
			return 1
		}
		within := false
		for _, r := range recent {
			if r.ID == runID {
				within = true
				break
			}
		}
		if !within {
			fmt.Fprintf(os.Stderr, "ERROR: journal: run %q is outside range - use `journal support %s` for the summary or unlock full history with a Supporter license\n", runID, runID)
			return 1
		}
	}
	tasks, err := store.TasksForRun(ctx, runID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal: %v\n", err)
		return 1
	}
	artifacts, err := store.ArtifactsForRun(ctx, runID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal: %v\n", err)
		return 1
	}
	if tasks == nil {
		tasks = []journal.Task{}
	}
	if artifacts == nil {
		artifacts = []journal.Artifact{}
	}
	var events []journal.Event
	if *trace {
		if _, err := license.RequireValidLicense(); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: journal: --trace requires a Supporter license - use `journal support %s` for the Community summary\n", runID)
			return 1
		}
		if *traceLimit <= 0 || *traceLimit > 10000 {
			fmt.Fprintln(os.Stderr, "ERROR: journal: --trace-limit must be between 1 and 10000")
			return 1
		}
		events, err = store.Events(ctx, runID, *traceLimit)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: journal: %v\n", err)
			return 1
		}
		if events == nil {
			events = []journal.Event{}
		}
	}
	out := runStatusOutput{Run: run, Tasks: tasks, Artifacts: artifacts, Events: events}
	if *format == "json" {
		data, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: journal: %v\n", err)
			return 1
		}
		fmt.Println(string(data))
		return 0
	}
	fmt.Fprintf(os.Stdout, "Run:     %s\nJob:     %s\nEngine:  %s\nStatus:  %s\nTrigger: %s\n",
		run.ID, run.JobName, run.Engine, run.Status, run.Trigger)
	if run.InstanceID != "" {
		fmt.Fprintf(os.Stdout, "Instance: %s\n", run.InstanceID)
	}
	fmt.Fprintf(os.Stdout, "Queued:  %s\n", displayTime(run.QueuedAt).Format(time.RFC3339))
	if !run.StartedAt.IsZero() {
		fmt.Fprintf(os.Stdout, "Started: %s\n", displayTime(run.StartedAt).Format(time.RFC3339))
	}
	if !run.FinishedAt.IsZero() {
		fmt.Fprintf(os.Stdout, "Finished: %s\n", displayTime(run.FinishedAt).Format(time.RFC3339))
		if !run.StartedAt.IsZero() {
			fmt.Fprintf(os.Stdout, "Duration: %s\n", run.FinishedAt.Sub(run.StartedAt).Round(time.Millisecond))
		}
	}
	if run.ErrorCategory != "" || run.ErrorMessage != "" {
		fmt.Fprintf(os.Stdout, "Error:   %s %s\n", run.ErrorCategory, run.ErrorMessage)
	}
	if len(tasks) > 0 {
		fmt.Fprintln(os.Stdout, "\nTASKS")
		printJournalTaskTable(tasks)
	}
	if len(artifacts) > 0 {
		fmt.Fprintln(os.Stdout, "\nARTIFACTS")
		for _, artifact := range artifacts {
			fmt.Fprintf(os.Stdout, "%s  %s  %s  %d bytes\n", artifact.StorageKey, artifact.Status, artifact.ArtifactPath, artifact.StoredSize)
		}
	}
	if *trace {
		fmt.Fprintln(os.Stdout, "\nTRACE")
		if err := writeTraceTable(os.Stdout, events, *columns); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: journal: %v\n", err)
			return 1
		}
	}
	return 0
}

type digestJob struct {
	Name          string        `json:"name"`
	Runs          int           `json:"runs"`
	Succeeded     int           `json:"succeeded"`
	Failed        int           `json:"failed"`
	Bytes         uint64        `json:"bytes"`
	Artifacts     int           `json:"artifacts"`
	TotalDuration time.Duration `json:"-"`
	TotalNS       int64         `json:"total_duration_ns"`
	AvgNS         int64         `json:"avg_duration_ns"`
}

type digestFailure struct {
	RunID    string `json:"run_id"`
	Job      string `json:"job"`
	At       string `json:"at"`
	Category string `json:"category"`
	Message  string `json:"message"`
}

type runDigest struct {
	InstanceID string          `json:"instance_id,omitempty"`
	Runs       int             `json:"runs"`
	Succeeded  int             `json:"succeeded"`
	Failed     int             `json:"failed"`
	Other      int             `json:"other"`
	Bytes      uint64          `json:"bytes"`
	Artifacts  int             `json:"artifacts"`
	TotalNS    int64           `json:"total_duration_ns"`
	AvgNS      int64           `json:"avg_duration_ns"`
	From       *time.Time      `json:"from,omitempty"`
	To         *time.Time      `json:"to,omitempty"`
	Jobs       []digestJob     `json:"jobs"`
	Failures   []digestFailure `json:"failures"`
}

func digestPeriod(from, to time.Time) string {
	from, to = displayTime(from), displayTime(to)
	if from.IsZero() || to.IsZero() {
		return ""
	}
	if from.Year() == to.Year() {
		return from.Format("Jan 2") + " \u2192 " + to.Format("Jan 2, 2006")
	}
	return from.Format("Jan 2, 2006") + " \u2192 " + to.Format("Jan 2, 2006")
}

func noteJournalWindow(store *journal.Store, filter journal.HistoryFilter, label, unit string, n int) {
	if filter.Since.IsZero() && filter.Until.IsZero() {
		return
	}
	oldest, newest, total, err := store.RunBounds(context.Background())
	if err != nil || total == 0 {
		return
	}
	span := displayTime(oldest).Format("2006-01-02") + " to " + displayTime(newest).Format("2006-01-02")
	if n == 0 {
		fmt.Fprintf(os.Stderr, "NOTE: journal %s: no %s in the requested window (journal holds %d runs from %s)\n", label, unit, total, span)
		return
	}
	if !filter.Since.IsZero() && journalDayBefore(filter.Since, oldest) {
		fmt.Fprintf(os.Stderr, "NOTE: journal %s: requested range starts before oldest retained run (%s); showing available history\n", label, displayTime(oldest).Format("2006-01-02"))
	}
}

func journalDayBefore(a, b time.Time) bool {
	ay, am, ad := a.In(time.Local).Date()
	by, bm, bd := b.In(time.Local).Date()
	if ay != by {
		return ay < by
	}
	if am != bm {
		return am < bm
	}
	return ad < bd
}

func digestWindowLabel(since, from, to string) string {
	if since != "" {
		return "last " + since
	}
	if from == "" && to == "" {
		return ""
	}
	if from == "" {
		return "through " + to
	}
	if to == "" {
		return "from " + from
	}
	return from + " \u2192 " + to
}

func derefTime(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

func humanBytes(n uint64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	v := float64(n) / 1024
	for i, u := range units {
		if v < 1024 || i == len(units)-1 {
			return fmt.Sprintf("%.1f %s", v, u)
		}
		v /= 1024
	}
	return fmt.Sprintf("%d B", n)
}

func humanDuration(d time.Duration) string {
	if d < time.Second {
		return d.Round(time.Millisecond).String()
	}
	s := int64(d.Round(time.Second).Seconds())
	h, m, sec := s/3600, (s%3600)/60, s%60
	if h > 0 {
		if m == 0 && sec == 0 {
			return fmt.Sprintf("%dhr", h)
		}
		if m == 0 {
			return fmt.Sprintf("%dhr %dsec", h, sec)
		}
		if sec == 0 {
			return fmt.Sprintf("%dhr %dmin", h, m)
		}
		return fmt.Sprintf("%dhr %dmin %dsec", h, m, sec)
	}
	if m > 0 {
		if sec == 0 {
			return fmt.Sprintf("%dmin", m)
		}
		return fmt.Sprintf("%dmin %dsec", m, sec)
	}
	return fmt.Sprintf("%dsec", sec)
}

func shortRunID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func summarizeJournalRuns(runs []journal.Run, artifacts map[string][]journal.Artifact) runDigest {
	out := runDigest{Failures: []digestFailure{}, Jobs: []digestJob{}}
	byJob := make(map[string]int)
	for _, run := range runs {
		switch run.Status {
		case journal.StatusSucceeded:
			out.Succeeded++
		case journal.StatusFailed:
			out.Failed++
			out.Failures = append(out.Failures, digestFailure{
				RunID: shortRunID(run.ID), Job: run.JobName,
				At: displayTime(run.FinishedAt).Format("Jan 2 15:04"), Category: run.ErrorCategory, Message: run.ErrorMessage,
			})
		default:
			out.Other++
		}
		out.Runs++
		idx, ok := byJob[run.JobName]
		if !ok {
			byJob[run.JobName] = len(out.Jobs)
			out.Jobs = append(out.Jobs, digestJob{Name: run.JobName})
			idx = len(out.Jobs) - 1
		}
		j := &out.Jobs[idx]
		j.Runs++
		if run.Status == journal.StatusSucceeded {
			j.Succeeded++
		} else if run.Status == journal.StatusFailed {
			j.Failed++
		}
		if !run.StartedAt.IsZero() && !run.FinishedAt.IsZero() {
			j.TotalNS += int64(run.FinishedAt.Sub(run.StartedAt))
		}
		for _, a := range artifacts[run.ID] {
			j.Bytes += uint64(a.StoredSize)
			j.Artifacts++
		}
	}
	for i := range out.Jobs {
		j := &out.Jobs[i]
		out.Bytes += j.Bytes
		out.Artifacts += j.Artifacts
		out.TotalNS += j.TotalNS
		if j.Runs > 0 {
			j.AvgNS = j.TotalNS / int64(j.Runs)
		}
	}
	var from, to time.Time
	first := true
	for _, run := range runs {
		end := run.FinishedAt
		if end.IsZero() {
			end = run.QueuedAt
		}
		if first || run.QueuedAt.Before(from) {
			from = run.QueuedAt
		}
		if first || end.After(to) {
			to = end
		}
		first = false
	}
	if !first {
		out.From = &from
		out.To = &to
	}
	if out.Runs > 0 {
		out.AvgNS = out.TotalNS / int64(out.Runs)
	}
	return out
}

func cmdJournalDigest(args []string) int {
	fs := flag.NewFlagSet("journal digest", flag.ExitOnError)
	stateDir := fs.String("state-dir", globalJournalDir, "Journal state directory")
	jobName := fs.String("job", "", "Filter by job name")
	status := fs.String("status", "", "Filter by status (Supporter)")
	since := fs.String("since", "", "Show runs queued within a duration, such as 24h or 168h (Supporter)")
	fromDate := fs.String("from", "", "Show runs queued at or after a date, such as 2026-12-01 (Supporter)")
	toDate := fs.String("to", "", "Show runs queued at or before a date, such as 2026-12-08 (Supporter)")
	limit := fs.Int("limit", 0, "Maximum runs to include")
	format := fs.String("format", "text", "Output format (text|json)")
	output := fs.String("output", "", "Write to a file instead of stdout")
	fs.Parse(args)
	if fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "ERROR: journal digest: unexpected arguments")
		return 1
	}
	filter, err := resolveHistoryFilter(*jobName, *status, *since, *fromDate, *toDate, *limit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal digest: %v\n", err)
		return 1
	}
	cfg := globalJournalConfig
	cfg.StateDir = *stateDir
	writer := io.Writer(os.Stdout)
	if *output != "" && *output != "-" {
		file, err := os.OpenFile(*output, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: journal digest: %v\n", err)
			return 1
		}
		defer file.Close()
		if err := os.Chmod(*output, 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: journal digest: %v\n", err)
			return 1
		}
		writer = file
	}
	runs, err := journal.QueryHistory(context.Background(), cfg, filter)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal digest: %v\n", err)
		return 1
	}
	if runs == nil {
		runs = []journal.Run{}
	}
	store, err := journal.OpenConfig(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal digest: %v\n", err)
		return 1
	}
	defer store.Close()
	noteJournalWindow(store, filter, "digest", "runs", len(runs))
	artifacts := make(map[string][]journal.Artifact, len(runs))
	for _, run := range runs {
		arts, err := store.ArtifactsForRun(context.Background(), run.ID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: journal digest: %v\n", err)
			return 1
		}
		artifacts[run.ID] = arts
	}
	d := summarizeJournalRuns(runs, artifacts)
	d.InstanceID = store.InstanceID()
	if *format == "json" {
		data, err := json.MarshalIndent(d, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: journal digest: %v\n", err)
			return 1
		}
		_, err = fmt.Fprintln(writer, string(data))
		return 0
	}
	if *format != "text" {
		fmt.Fprintf(os.Stderr, "ERROR: journal digest: unsupported format %q\n", *format)
		return 1
	}
	if d.InstanceID != "" {
		fmt.Fprintf(writer, "Instance: %s\n\n", d.InstanceID)
	}
	if len(runs) == 0 {
		if !filter.Since.IsZero() || !filter.Until.IsZero() {
			fmt.Fprintln(writer, "No runs in the requested window")
		} else {
			fmt.Fprintln(writer, "No job runs found")
		}
		return 0
	}
	if label := digestWindowLabel(*since, *fromDate, *toDate); label != "" {
		fmt.Fprintf(writer, "Journal digest: %s (%d runs)\n\n", label, d.Runs)
	} else if period := digestPeriod(derefTime(d.From), derefTime(d.To)); period != "" {
		fmt.Fprintf(writer, "Journal digest: %s (%d runs)\n\n", period, d.Runs)
	} else {
		fmt.Fprintf(writer, "Journal digest: %d runs\n\n", d.Runs)
	}
	fmt.Fprintf(writer, "OVERVIEW\n")
	overview := fmt.Sprintf("%d succeeded", d.Succeeded)
	if d.Failed > 0 {
		overview += fmt.Sprintf(", %d failed", d.Failed)
	}
	if d.Other > 0 {
		overview += fmt.Sprintf(", %d other", d.Other)
	}
	fmt.Fprintf(writer, "  runs:      %d (%s)\n", d.Runs, overview)
	fmt.Fprintf(writer, "  data:      %s in %d artifacts\n", humanBytes(d.Bytes), d.Artifacts)
	fmt.Fprintf(writer, "  runtime:   %s total, %s avg per run\n", humanDuration(time.Duration(d.TotalNS)), humanDuration(time.Duration(d.AvgNS)))
	fmt.Fprintf(writer, "\nBY JOB\n")
	fmt.Fprintf(writer, "%-20s %-6s %-14s %-10s %s\n", "JOB", "RUNS", "RESULT", "DATA", "AVG")
	for _, j := range d.Jobs {
		result := fmt.Sprintf("%d ok", j.Succeeded)
		if j.Failed > 0 {
			result += fmt.Sprintf(", %d failed", j.Failed)
		}
		fmt.Fprintf(writer, "%-20s %-6d %-14s %-10s %s avg\n", j.Name, j.Runs, result, humanBytes(j.Bytes), humanDuration(time.Duration(j.AvgNS)))
	}
	if len(d.Failures) > 0 {
		fmt.Fprintf(writer, "\nFAILURES (%d)\n", len(d.Failures))
		for _, f := range d.Failures {
			msg := f.Message
			if len(msg) > 60 {
				msg = msg[:57] + "..."
			}
			if f.Category != "" {
				if msg != "" {
					msg = f.Category + ": " + msg
				} else {
					msg = f.Category
				}
			}
			fmt.Fprintf(writer, "  %-12s %-20s %s (%s)\n", f.At, f.Job, msg, f.RunID)
		}
	}
	return 0
}

type journalHealth struct {
	Path          string     `json:"path"`
	SizeBytes     int64      `json:"size_bytes"`
	Runs          int        `json:"runs"`
	OldestRun     *time.Time `json:"oldest_run,omitempty"`
	NewestRun     *time.Time `json:"newest_run,omitempty"`
	Events        int        `json:"events"`
	Tasks         int        `json:"tasks"`
	Artifacts     int        `json:"artifacts"`
	ArtifactBytes int64      `json:"artifact_bytes"`
}

func cmdJournalHealth(args []string) int {
	fs := flag.NewFlagSet("journal health", flag.ExitOnError)
	stateDir := fs.String("state-dir", globalJournalDir, "Journal state directory")
	format := fs.String("format", "text", "Output format (text|json)")
	output := fs.String("output", "", "Write to a file instead of stdout")
	fs.Parse(args)
	if fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "ERROR: journal health: unexpected arguments")
		return 1
	}
	cfg := globalJournalConfig
	cfg.StateDir = *stateDir
	store, err := journal.OpenConfig(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal health: %v\n", err)
		return 1
	}
	defer store.Close()
	ctx := context.Background()
	oldest, newest, total, err := store.RunBounds(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal health: %v\n", err)
		return 1
	}
	events, err := store.CountEvents(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal health: %v\n", err)
		return 1
	}
	tasks, err := store.CountTasks(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal health: %v\n", err)
		return 1
	}
	artifacts, artifactBytes, err := store.ArtifactTotals(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal health: %v\n", err)
		return 1
	}
	dbPath := filepath.Join(cfg.StateDir, "dbb.db")
	var sizeBytes int64
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if info, err := os.Stat(dbPath + suffix); err == nil {
			sizeBytes += info.Size()
		}
	}
	h := journalHealth{
		Path: dbPath, SizeBytes: sizeBytes, Runs: total,
		Events: events, Tasks: tasks, Artifacts: artifacts, ArtifactBytes: artifactBytes,
	}
	if total > 0 {
		h.OldestRun, h.NewestRun = &oldest, &newest
	}
	writer := io.Writer(os.Stdout)
	if *output != "" && *output != "-" {
		file, err := os.OpenFile(*output, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: journal health: %v\n", err)
			return 1
		}
		defer file.Close()
		if err := os.Chmod(*output, 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: journal health: %v\n", err)
			return 1
		}
		writer = file
	}
	switch strings.ToLower(*format) {
	case "json":
		data, err := json.MarshalIndent(h, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: journal health: %v\n", err)
			return 1
		}
		if _, err := fmt.Fprintln(writer, string(data)); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: journal health: %v\n", err)
			return 1
		}
		return 0
	case "text", "human", "":
		fmt.Fprintf(writer, "Journal: %s\n", h.Path)
		fmt.Fprintf(writer, "  size:      %s on disk\n", humanBytes(uint64(h.SizeBytes)))
		if h.Runs > 0 {
			fmt.Fprintf(writer, "  runs:      %d (oldest %s, newest %s)\n",
				h.Runs, displayTime(*h.OldestRun).Format("2006-01-02"), displayTime(*h.NewestRun).Format("2006-01-02"))
		} else {
			fmt.Fprintln(writer, "  runs:      0 (no runs retained)")
		}
		fmt.Fprintf(writer, "  events:    %d\n", h.Events)
		fmt.Fprintf(writer, "  tasks:     %d\n", h.Tasks)
		fmt.Fprintf(writer, "  artifacts: %d (%s stored)\n", h.Artifacts, humanBytes(uint64(h.ArtifactBytes)))
		return 0
	default:
		fmt.Fprintf(os.Stderr, "ERROR: journal health: unsupported format %q\n", *format)
		return 1
	}
}
