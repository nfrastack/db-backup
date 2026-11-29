// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/journal"
)

type statusOutput struct {
	Active []journal.Run `json:"active"`
	Latest []journal.Run `json:"latest"`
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
	trace := fs.Bool("trace", false, "Include trace for a run ID")
	traceLimit := fs.Int("trace-limit", 1000, "Maximum trace events")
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
	if positional != "" {
		if _, err := store.Run(ctx, positional); err == nil {
			return cmdStatusRun(positional, filteredArgs)
		} else if !errors.Is(err, sql.ErrNoRows) {
			fmt.Fprintf(os.Stderr, "ERROR: status: %v\n", err)
			return 1
		}
		if *trace {
			fmt.Fprintln(os.Stderr, "ERROR: status: --trace requires a valid run ID")
			return 1
		}
		_ = traceLimit
	}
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
	out := statusOutput{Active: active, Latest: latest}
	if *format == "json" {
		data, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: status: %v\n", err)
			return 1
		}
		fmt.Println(string(data))
		return 0
	}
	if len(out.Active) > 0 {
		fmt.Fprintln(os.Stdout, "ACTIVE")
		fmt.Fprintf(os.Stdout, "%-12s %-20s %-10s %-10s %s\n", "RUN ID", "JOB", "ENGINE", "STATUS", "QUEUED")
		for _, run := range out.Active {
			fmt.Fprintf(os.Stdout, "%-12s %-20s %-10s %-10s %s\n", run.ID, run.JobName, run.Engine, run.Status, run.QueuedAt.Format(time.RFC3339))
		}
		fmt.Fprintln(os.Stdout)
	}
	if len(out.Latest) > 0 {
		fmt.Fprintln(os.Stdout, "LATEST")
		fmt.Fprintf(os.Stdout, "%-20s %-10s %-10s %-12s %s\n", "JOB", "ENGINE", "STATUS", "RUN ID", "FINISHED")
		for _, run := range out.Latest {
			finished := "-"
			if !run.FinishedAt.IsZero() {
				finished = run.FinishedAt.Format(time.RFC3339)
			}
			fmt.Fprintf(os.Stdout, "%-20s %-10s %-10s %-12s %s\n", run.JobName, run.Engine, run.Status, run.ID, finished)
		}
		return 0
	}
	fmt.Fprintln(os.Stdout, "No job runs recorded")
	return 0
}

type runStatusOutput struct {
	Run       journal.Run        `json:"run"`
	Tasks     []journal.Task     `json:"tasks"`
	Artifacts []journal.Artifact `json:"artifacts"`
	Events    []journal.Event    `json:"events,omitempty"`
}

func cmdStatusRun(runID string, args []string) int {
	fs := flag.NewFlagSet("status "+runID, flag.ExitOnError)
	stateDir := fs.String("state-dir", globalJournalDir, "Journal state directory")
	format := fs.String("format", "text", "Output format (text|json)")
	trace := fs.Bool("trace", false, "Include the structured event trace")
	traceLimit := fs.Int("trace-limit", 1000, "Maximum trace events")
	fs.Parse(args)
	cfg := globalJournalConfig
	cfg.StateDir = *stateDir
	store, err := journal.OpenConfig(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: status: %v\n", err)
		return 1
	}
	defer store.Close()
	ctx := context.Background()
	run, err := store.Run(ctx, runID)
	if errors.Is(err, sql.ErrNoRows) {
		fmt.Fprintf(os.Stderr, "ERROR: status: run %q not found\n", runID)
		return 1
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: status: %v\n", err)
		return 1
	}
	tasks, err := store.TasksForRun(ctx, runID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: status: %v\n", err)
		return 1
	}
	artifacts, err := store.ArtifactsForRun(ctx, runID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: status: %v\n", err)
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
			fmt.Fprintln(os.Stderr, "ERROR: status: --trace-limit must be between 1 and 10000")
			return 1
		}
		events, err = store.Events(ctx, runID, *traceLimit)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: status: %v\n", err)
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
			fmt.Fprintf(os.Stderr, "ERROR: status: %v\n", err)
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
		fmt.Fprintf(os.Stdout, "%-4s %-16s %-12s %-10s %s\n", "SEQ", "TASK", "STATUS", "DURATION", "ERROR")
		for _, task := range tasks {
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
			fmt.Fprintf(os.Stdout, "%02d  %-16s %-12s %-10s %s\n", task.TaskSeq, task.TaskID, task.Status, duration, errorText)
		}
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

func cmdStatusVersions(args []string) int {
	fs := flag.NewFlagSet("status versions", flag.ExitOnError)
	stateDir := fs.String("state-dir", globalJournalDir, "Journal state directory")
	eventType := fs.String("type", "", "Filter by event type")
	limit := fs.Int("limit", 100, "Maximum events to return")
	format := fs.String("format", "text", "Output format (text|json)")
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
	fmt.Fprintf(os.Stdout, "%-20s %-18s %-16s %-16s %-10s %-12s %s\n",
		"TIME", "EVENT", "VERSION", "PREVIOUS", "MODE", "ENVIRONMENT", "HOST")
	for _, event := range events {
		fmt.Fprintf(os.Stdout, "%-20s %-18s %-16s %-16s %-10s %-12s %s\n",
			event.OccurredAt.Format(time.RFC3339), event.Type, event.ToolVersion,
			event.PreviousVersion, event.ExecutionMode, event.Environment, event.Hostname)
	}
	return 0
}
