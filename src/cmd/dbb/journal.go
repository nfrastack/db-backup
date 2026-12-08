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
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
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
	flat := make(map[string]string, len(fields)/2)
	for i := 0; i+1 < len(fields); i += 2 {
		if k, ok := fields[i].(string); ok {
			flat[k] = fmt.Sprintf("%v", fields[i+1])
		}
	}
	entry := journal.BufferedLog{
		OccurredAt: time.Now().UTC(),
		Level:      strings.ToLower(level.String()),
		Action:     action,
		Message:    msg,
		Fields:     flat,
	}
	if level >= floor {
		store, err := journal.OpenConfig(globalJournalConfig)
		if err != nil {
			return
		}
		defer store.Close()
		_ = store.AppendEvent(context.Background(), runID, "log", "logger", entry.OccurredAt,
			map[string]any{"level": entry.Level, "action": entry.Action, "message": entry.Message, "fields": entry.Fields})
		return
	}
	journal.BufferRunLog(runID, entry)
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
			Kind: event.Kind, Name: event.Name, Attempt: event.Attempt,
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

func resolveHistoryFilter(jobName, status, since string, limit int) (journal.HistoryFilter, error) {
	if limit < 0 {
		return journal.HistoryFilter{}, fmt.Errorf("--limit cannot be negative")
	}
	filter := journal.HistoryFilter{JobName: jobName, Status: status, Limit: limit}
	if since != "" {
		duration, err := time.ParseDuration(since)
		if err != nil || duration <= 0 {
			return journal.HistoryFilter{}, fmt.Errorf("--since must be a positive duration, such as 24h")
		}
		filter.Since = time.Now().UTC().Add(-duration)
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
	limit := fs.Int("limit", 0, "Maximum runs to return")
	format := fs.String("format", "text", "Output format (text|json)")
	fs.Parse(args)
	if fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "ERROR: journal: unexpected arguments")
		return 1
	}
	filter, err := resolveHistoryFilter(*jobName, *status, *since, *limit)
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
	if *format == "json" {
		data, err := json.MarshalIndent(runs, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: journal: %v\n", err)
			return 1
		}
		fmt.Println(string(data))
		return 0
	}
	if err := writeRunHistoryText(os.Stdout, runs); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: journal: %v\n", err)
		return 1
	}
	return 0
}

func cmdExport(args []string) int {
	fs := flag.NewFlagSet("journal export", flag.ExitOnError)
	kind := fs.String("kind", "runs", "Data to export (runs|artifacts|events)")
	stateDir := fs.String("state-dir", globalJournalDir, "Journal state directory")
	jobName := fs.String("job", "", "Filter by job name")
	status := fs.String("status", "", "Filter by status (supporter)")
	since := fs.String("since", "", "Show records within a duration, such as 24h or 168h (supporter)")
	databaseName := fs.String("database", "", "Filter artifacts by database name")
	storageKey := fs.String("storage", "", "Filter artifacts by storage destination (supporter)")
	runID := fs.String("run", "", "Export events for a run ID")
	limit := fs.Int("limit", 0, "Maximum rows to return")
	format := fs.String("format", "text", "Output format (text|json|csv)")
	output := fs.String("output", "", "Write to a file instead of stdout")
	fs.Parse(args)
	if fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "ERROR: export: unexpected arguments")
		return 1
	}
	*kind = strings.ToLower(*kind)
	if *kind != "runs" && *kind != "artifacts" && *kind != "events" {
		fmt.Fprintf(os.Stderr, "ERROR: export: unsupported kind %q\n", *kind)
		return 1
	}
	if *kind == "runs" && (*databaseName != "" || *storageKey != "" || *runID != "") {
		fmt.Fprintln(os.Stderr, "ERROR: export: --database, --storage, and --run are not valid for --kind runs")
		return 1
	}
	if *kind == "events" {
		if *runID == "" {
			fmt.Fprintln(os.Stderr, "ERROR: export: --kind events requires --run")
			return 1
		}
		if *jobName != "" || *status != "" || *since != "" || *databaseName != "" || *storageKey != "" {
			fmt.Fprintln(os.Stderr, "ERROR: export: event export only supports --run and --limit")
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
	switch *kind {
	case "runs":
		filter, filterErr := resolveHistoryFilter(*jobName, *status, *since, *limit)
		if filterErr != nil {
			fmt.Fprintf(os.Stderr, "ERROR: export: %v\n", filterErr)
			return 1
		}
		var runs []journal.Run
		runs, err = journal.QueryHistory(context.Background(), cfg, filter)
		if err == nil {
			err = writeArtifactExportFormat(writer, strings.ToLower(*format), "runs", runs, nil)
		}
	case "artifacts":
		filter := journal.ArtifactFilter{
			RunID: *runID, JobName: *jobName, DatabaseName: *databaseName, Status: *status,
			StorageKey: *storageKey, Since: sinceTime, Limit: *limit,
		}
		var artifacts []journal.Artifact
		artifacts, err = journal.QueryArtifacts(context.Background(), cfg, filter)
		if err == nil {
			err = writeArtifactExportFormat(writer, strings.ToLower(*format), "artifacts", nil, artifacts)
		}
	case "events":
		var events []journal.Event
		events, err = journal.QueryEvents(context.Background(), cfg, *runID, *limit)
		if err == nil {
			err = writeEventHistory(writer, strings.ToLower(*format), events)
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: export: %v\n", err)
		return 1
	}
	return 0
}

func writeArtifactExportFormat(writer io.Writer, format, kind string, runs []journal.Run, artifacts []journal.Artifact) error {
	if kind == "runs" {
		switch format {
		case "text", "human":
			return writeRunHistoryText(writer, runs)
		case "json":
			return writeRunHistoryJSON(writer, runs)
		case "csv":
			return writeRunHistoryCSV(writer, runs)
		}
	}
	switch format {
	case "text", "human":
		return writeArtifactHistoryText(writer, artifacts)
	case "json":
		return writeArtifactHistoryJSON(writer, artifacts)
	case "csv":
		return writeArtifactHistoryCSV(writer, artifacts)
	}
	return fmt.Errorf("unsupported format %q", format)
}

func writeRunHistoryText(writer io.Writer, runs []journal.Run) error {
	if len(runs) == 0 {
		_, err := fmt.Fprintln(writer, "No job runs found")
		return err
	}
	if _, err := fmt.Fprintf(writer, "%-12s %-20s %-10s %-10s %-20s %-20s %s\n",
		"RUN ID", "JOB", "ENGINE", "STATUS", "QUEUED", "FINISHED", "ERROR"); err != nil {
		return err
	}
	for _, run := range runs {
		finished := "-"
		if !run.FinishedAt.IsZero() {
			finished = run.FinishedAt.Format(time.RFC3339)
		}
		if _, err := fmt.Fprintf(writer, "%-12s %-20s %-10s %-10s %-20s %-20s %s\n",
			run.ID, run.JobName, run.Engine, run.Status,
			run.QueuedAt.Format(time.RFC3339), finished, run.ErrorCategory); err != nil {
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
	}); err != nil {
		return err
	}
	for _, run := range runs {
		startedAt, finishedAt := "", ""
		if !run.StartedAt.IsZero() {
			startedAt = run.StartedAt.Format(time.RFC3339Nano)
		}
		if !run.FinishedAt.IsZero() {
			finishedAt = run.FinishedAt.Format(time.RFC3339Nano)
		}
		if err := csvWriter.Write([]string{
			run.ID, run.JobName, run.JobRevision, run.Trigger, run.Engine, run.Status,
			fmt.Sprint(run.Attempt), run.QueuedAt.Format(time.RFC3339Nano), startedAt, finishedAt,
			run.ErrorCategory, run.ErrorMessage, run.ToolVersion, run.ToolCommit, run.ToolEdition,
			run.ExecutionMode, run.Environment, run.Hostname,
		}); err != nil {
			return err
		}
	}
	csvWriter.Flush()
	return csvWriter.Error()
}

func writeArtifactHistoryText(writer io.Writer, artifacts []journal.Artifact) error {
	if len(artifacts) == 0 {
		_, err := fmt.Fprintln(writer, "No artifacts found")
		return err
	}
	if _, err := fmt.Fprintf(writer, "%-12s %-20s %-20s %-12s %-10s %12s %12s %s\n",
		"RUN ID", "JOB", "DATABASE", "STATUS", "STORAGE", "RAW BYTES", "STORED", "ARTIFACT"); err != nil {
		return err
	}
	for _, artifact := range artifacts {
		if _, err := fmt.Fprintf(writer, "%-12s %-20s %-20s %-12s %-10s %12d %12d %s\n",
			artifact.RunID, artifact.JobName, artifact.DatabaseName, artifact.Status,
			artifact.StorageKey, artifact.RawSize, artifact.StoredSize, artifact.ArtifactPath); err != nil {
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
			artifact.ToolVersion, artifact.ToolEdition, artifact.CreatedAt.Format(time.RFC3339Nano),
		}); err != nil {
			return err
		}
	}
	csvWriter.Flush()
	return csvWriter.Error()
}

func writeEventHistory(writer io.Writer, format string, events []journal.Event) error {
	switch format {
	case "text", "human":
		if len(events) == 0 {
			_, err := fmt.Fprintln(writer, "No events found")
			return err
		}
		if _, err := fmt.Fprintf(writer, "%-4s %-20s %-18s %-10s %s\n", "SEQ", "TIME", "EVENT", "ACTOR", "PAYLOAD"); err != nil {
			return err
		}
		for _, event := range events {
			if _, err := fmt.Fprintf(writer, "%-4d %-20s %-18s %-10s %s\n",
				event.Sequence, event.OccurredAt.Format(time.RFC3339Nano), event.Type, event.Actor, event.PayloadJSON); err != nil {
				return err
			}
		}
		return nil
	case "json":
		data, err := json.MarshalIndent(events, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(writer, string(data))
		return err
	case "csv":
		csvWriter := csv.NewWriter(writer)
		if err := csvWriter.Write([]string{"sequence", "occurred_at", "type", "actor", "payload_json"}); err != nil {
			return err
		}
		for _, event := range events {
			if err := csvWriter.Write([]string{
				fmt.Sprint(event.Sequence), event.OccurredAt.Format(time.RFC3339Nano),
				event.Type, event.Actor, event.PayloadJSON,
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
	fmt.Fprintf(os.Stdout, "Queued:  %s\n", run.QueuedAt.Format(time.RFC3339))
	if !run.StartedAt.IsZero() {
		fmt.Fprintf(os.Stdout, "Started: %s\n", run.StartedAt.Format(time.RFC3339))
	}
	if !run.FinishedAt.IsZero() {
		fmt.Fprintf(os.Stdout, "Finished: %s\n", run.FinishedAt.Format(time.RFC3339))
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
		fmt.Fprintf(os.Stdout, "%-4s %-20s %-18s %-10s %s\n", "SEQ", "TIME", "EVENT", "ACTOR", "PAYLOAD")
		for _, event := range events {
			fmt.Fprintf(os.Stdout, "%-4d %-20s %-18s %-10s %s\n",
				event.Sequence, event.OccurredAt.Format(time.RFC3339Nano), event.Type, event.Actor, event.PayloadJSON)
		}
	}
	return 0
}
