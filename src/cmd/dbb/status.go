// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/journal"
)

func statusActiveColumns() []textColumn {
	return []textColumn{
		{"id", "RUN ID", 12},
		{"job", "JOB", 20},
		{"engine", "ENGINE", 10},
		{"status", "STATUS", 10},
		{"queued", "QUEUED", 25},
	}
}

func statusLatestColumns() []textColumn {
	return []textColumn{
		{"job", "JOB", 20},
		{"engine", "ENGINE", 10},
		{"status", "STATUS", 10},
		{"id", "RUN ID", 12},
		{"finished", "FINISHED", 25},
	}
}

func statusVersionColumns() []textColumn {
	return []textColumn{
		{"time", "TIME", 25},
		{"event", "EVENT", 18},
		{"version", "VERSION", 16},
		{"previous", "PREVIOUS", 16},
		{"mode", "MODE", 10},
		{"environment", "ENVIRONMENT", 12},
		{"host", "HOST", 0},
	}
}

func filterTableColumns(table, selected []textColumn) []textColumn {
	keep := make(map[string]bool, len(selected))
	for _, c := range selected {
		keep[c.key] = true
	}
	var out []textColumn
	for _, c := range table {
		if keep[c.key] {
			out = append(out, c)
		}
	}
	return out
}

func renderStatusTable(writer io.Writer, cols []textColumn, rows []map[string]string) {
	hdr := make([]any, len(cols))
	for i, c := range cols {
		hdr[i] = c.header
	}
	fmt.Fprintf(writer, textTableFormat(cols), hdr...)
	for _, r := range rows {
		vals := make([]any, len(cols))
		for i, c := range cols {
			vals[i] = r[c.key]
		}
		fmt.Fprintf(writer, textTableFormat(cols), vals...)
	}
}

type statusOutput struct {
	Instance string        `json:"instance_id,omitempty"`
	Active   []journal.Run `json:"active"`
	Latest   []journal.Run `json:"latest"`
}

func cmdStatus(args []string) int {
	if len(args) > 0 && args[0] == "versions" {
		return cmdStatusVersions(args[1:])
	}
	positional := ""
	filteredArgs := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		positional = args[0]
		filteredArgs = args[1:]
	}
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	stateDir := fs.String("state-dir", globalJournalDir, "Journal state directory")
	jobName := fs.String("job", positional, "Filter by job name")
	format := fs.String("format", "text", "Output format (text|json)")
	columns := fs.String("columns", "", "Comma-separated columns to show in text output (default all)")
	fs.Parse(filteredArgs)
	if positional != "" && *jobName != positional {
		fmt.Fprintln(os.Stderr, "ERROR: status: positional name and --job cannot be combined")
		return 1
	}

	cfg := globalJournalConfig
	cfg.StateDir = *stateDir
	store, err := journal.OpenConfig(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: status: %v\n", err)
		return 1
	}
	defer store.Close()
	ctx := context.Background()
	active, err := store.ActiveRuns(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: status: %v\n", err)
		return 1
	}
	recent, err := store.RecentRuns(ctx, *jobName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: status: %v\n", err)
		return 1
	}
	if *jobName != "" {
		filtered := active[:0]
		for _, run := range active {
			if run.JobName == *jobName {
				filtered = append(filtered, run)
			}
		}
		active = filtered
	}
	if active == nil {
		active = []journal.Run{}
	}
	latest := make([]journal.Run, 0)
	seen := make(map[string]bool)
	for _, run := range recent {
		if seen[run.JobName] {
			continue
		}
		seen[run.JobName] = true
		latest = append(latest, run)
	}
	out := statusOutput{Instance: store.InstanceID(), Active: active, Latest: latest}
	if *format == "json" {
		data, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: status: %v\n", err)
			return 1
		}
		fmt.Println(string(data))
		return 0
	}
	if out.Instance != "" {
		fmt.Fprintf(os.Stdout, "Instance: %s\n", out.Instance)
	}
	if len(out.Active) > 0 {
		selected, err := parseColumnsFlag(*columns, runListColumns())
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: status: %v\n", err)
			return 1
		}
		cols := filterTableColumns(statusActiveColumns(), selected)
		if len(cols) == 0 {
			fmt.Fprintf(os.Stderr, "ERROR: status: no --columns values apply to ACTIVE (valid: id, job, engine, status, queued)\n")
			return 1
		}
		rows := make([]map[string]string, 0, len(out.Active))
		for _, run := range out.Active {
			rows = append(rows, map[string]string{
				"id": run.ID, "job": run.JobName, "engine": run.Engine,
				"status": run.Status, "queued": displayTime(run.QueuedAt).Format(time.RFC3339),
			})
		}
		fmt.Fprintln(os.Stdout, "ACTIVE")
		renderStatusTable(os.Stdout, cols, rows)
		fmt.Fprintln(os.Stdout)
	}
	if len(out.Latest) > 0 {
		selected, err := parseColumnsFlag(*columns, runListColumns())
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: status: %v\n", err)
			return 1
		}
		cols := filterTableColumns(statusLatestColumns(), selected)
		if len(cols) == 0 {
			fmt.Fprintf(os.Stderr, "ERROR: status: no --columns values apply to LATEST (valid: job, engine, status, id, finished)\n")
			return 1
		}
		rows := make([]map[string]string, 0, len(out.Latest))
		for _, run := range out.Latest {
			finished := "-"
			if !run.FinishedAt.IsZero() {
				finished = displayTime(run.FinishedAt).Format(time.RFC3339)
			}
			rows = append(rows, map[string]string{
				"job": run.JobName, "engine": run.Engine, "status": run.Status,
				"id": run.ID, "finished": finished,
			})
		}
		fmt.Fprintln(os.Stdout, "LATEST")
		renderStatusTable(os.Stdout, cols, rows)
		return 0
	}
	fmt.Fprintln(os.Stdout, "No job runs recorded")
	return 0
}

func cmdStatusVersions(args []string) int {
	fs := flag.NewFlagSet("status versions", flag.ExitOnError)
	stateDir := fs.String("state-dir", globalJournalDir, "Journal state directory")
	eventType := fs.String("type", "", "Filter by event type")
	limit := fs.Int("limit", 100, "Maximum events to return")
	format := fs.String("format", "text", "Output format (text|json)")
	columns := fs.String("columns", "", "Comma-separated columns to show in text output (default all)")
	fs.Parse(args)
	if *limit <= 0 || *limit > 1000 {
		fmt.Fprintln(os.Stderr, "ERROR: status versions: --limit must be between 1 and 1000")
		return 1
	}
	cfg := globalJournalConfig
	cfg.StateDir = *stateDir
	store, err := journal.OpenConfig(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: status versions: %v\n", err)
		return 1
	}
	defer store.Close()
	events, err := store.ListToolEvents(context.Background(), *eventType, *limit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: status versions: %v\n", err)
		return 1
	}
	if events == nil {
		events = []journal.ToolEvent{}
	}
	if *format == "json" {
		data, err := json.MarshalIndent(events, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: status versions: %v\n", err)
			return 1
		}
		fmt.Println(string(data))
		return 0
	}
	if len(events) == 0 {
		fmt.Fprintln(os.Stdout, "No version events recorded")
		return 0
	}
	versionCols, err := parseColumnsFlag(*columns, statusVersionColumns())
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: status versions: %v\n", err)
		return 1
	}
	versionRows := make([]map[string]string, 0, len(events))
	for _, event := range events {
		versionRows = append(versionRows, map[string]string{
			"time":  displayTime(event.OccurredAt).Format(time.RFC3339),
			"event": event.Type, "version": event.ToolVersion,
			"previous": event.PreviousVersion, "mode": event.ExecutionMode,
			"environment": event.Environment, "host": event.Hostname,
		})
	}
	renderStatusTable(os.Stdout, versionCols, versionRows)
	return 0
}
