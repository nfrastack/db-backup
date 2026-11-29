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
	"time"

	"github.com/nfrastack/db-backup/internal/journal"
)

type historyFilter = journal.HistoryFilter

func cmdHistory(args []string) int {
	fs := flag.NewFlagSet("history", flag.ExitOnError)
	stateDir := fs.String("state-dir", globalJournalDir, "Journal state directory")
	jobName := fs.String("job", "", "Filter by job name")
	status := fs.String("status", "", "Filter by status (supporter)")
	since := fs.String("since", "", "Show runs queued within a duration, such as 24h or 168h (supporter)")
	limit := fs.Int("limit", 0, "Maximum runs to return")
	format := fs.String("format", "text", "Output format (text|json)")
	fs.Parse(args)
	if fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "ERROR: history: unexpected arguments")
		return 1
	}
	if *limit < 0 {
		fmt.Fprintln(os.Stderr, "ERROR: history: --limit cannot be negative")
		return 1
	}
	filter := historyFilter{JobName: *jobName, Status: *status, Limit: *limit}
	if *since != "" {
		duration, err := time.ParseDuration(*since)
		if err != nil || duration <= 0 {
			fmt.Fprintln(os.Stderr, "ERROR: history: --since must be a positive duration, such as 24h")
			return 1
		}
		filter.Since = time.Now().UTC().Add(-duration)
	}
	cfg := globalJournalConfig
	cfg.StateDir = *stateDir
	runs, err := journal.QueryHistory(context.Background(), cfg, filter)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: history: %v\n", err)
		return 1
	}
	if runs == nil {
		runs = []journal.Run{}
	}
	if *format == "json" {
		data, err := json.MarshalIndent(runs, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: history: %v\n", err)
			return 1
		}
		fmt.Println(string(data))
		return 0
	}
	if len(runs) == 0 {
		fmt.Fprintln(os.Stdout, "No job runs found")
		return 0
	}
	fmt.Fprintf(os.Stdout, "%-12s %-20s %-10s %-10s %-20s %-20s %s\n",
		"RUN ID", "JOB", "ENGINE", "STATUS", "QUEUED", "FINISHED", "ERROR")
	for _, run := range runs {
		finished := "-"
		if !run.FinishedAt.IsZero() {
			finished = run.FinishedAt.Format(time.RFC3339)
		}
		fmt.Fprintf(os.Stdout, "%-12s %-20s %-10s %-10s %-20s %-20s %s\n",
			run.ID, run.JobName, run.Engine, run.Status,
			run.QueuedAt.Format(time.RFC3339), finished, run.ErrorCategory)
	}
	return 0
}
