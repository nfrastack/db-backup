// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/journal"
)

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
		fmt.Fprintln(os.Stdout, "ACTIVE")
		fmt.Fprintf(os.Stdout, "%-12s %-20s %-10s %-10s %s\n", "RUN ID", "JOB", "ENGINE", "STATUS", "QUEUED")
		for _, run := range out.Active {
			fmt.Fprintf(os.Stdout, "%-12s %-20s %-10s %-10s %s\n", run.ID, run.JobName, run.Engine, run.Status, displayTime(run.QueuedAt).Format(time.RFC3339))
		}
		fmt.Fprintln(os.Stdout)
	}
	if len(out.Latest) > 0 {
		fmt.Fprintln(os.Stdout, "LATEST")
		fmt.Fprintf(os.Stdout, "%-20s %-10s %-10s %-12s %s\n", "JOB", "ENGINE", "STATUS", "RUN ID", "FINISHED")
		for _, run := range out.Latest {
			finished := "-"
			if !run.FinishedAt.IsZero() {
				finished = displayTime(run.FinishedAt).Format(time.RFC3339)
			}
			fmt.Fprintf(os.Stdout, "%-20s %-10s %-10s %-12s %s\n", run.JobName, run.Engine, run.Status, run.ID, finished)
		}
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
			displayTime(event.OccurredAt).Format(time.RFC3339), event.Type, event.ToolVersion,
			event.PreviousVersion, event.ExecutionMode, event.Environment, event.Hostname)
	}
	return 0
}
