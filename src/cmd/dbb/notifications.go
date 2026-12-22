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
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/license"
	"github.com/nfrastack/db-backup/internal/log"
	"github.com/nfrastack/db-backup/internal/notification"
	"github.com/nfrastack/db-backup/internal/scheduler/runner"
)

func recordJournalNotificationTask(job config.JobConfig, event runner.TaskEvent) {
	eventType := ""
	severity := "info"
	payload := map[string]any{}
	switch event.Action {
	case "start":
		eventType = journal.EventTaskStarted
	case "finish":
		switch event.Status {
		case journal.StatusSucceeded:
			eventType = journal.EventTaskSucceeded
		case journal.StatusFailed:
			eventType = journal.EventTaskFailed
			severity = "error"
			if event.ErrorCategory != "" {
				payload["category"] = event.ErrorCategory
			}
			if event.ErrorMessage != "" {
				payload["message"] = strings.ReplaceAll(strings.TrimSpace(event.ErrorMessage), "\n", " ")
			}
		}
	}
	if eventType == "" {
		return
	}
	if event.Database != "" {
		payload["database"] = event.Database
	}
	key := event.RunID + ":" + event.TaskID + ":" + strings.TrimPrefix(eventType, "task.")
	if err := notification.Emit(context.Background(), globalJournalConfig, job.NotificationCfg, journal.NotificationEvent{
		Key: key, RunID: event.RunID, Type: eventType, Severity: severity, JobName: job.Name,
		Engine: job.Type, Status: event.Status, TaskID: event.TaskID, TaskSeq: event.TaskSeq,
		TaskKind: event.Phase, TaskName: event.Name, Payload: payload, OccurredAt: event.OccurredAt,
	}); err != nil {
		log.Warn("notifications", "task event failed", "run_id", event.RunID, "task_id", event.TaskID, "error", err.Error())
	}
}

func cmdNotifications(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "ERROR: notifications: expected subcommand test, list, history, digest, retry, or replay")
		return 1
	}
	switch args[0] {
	case "test":
		return cmdNotificationsTest(args[1:])
	case "list":
		return cmdNotificationsList(args[1:])
	case "history":
		return cmdNotificationsHistory(args[1:])
	case "digest":
		return cmdNotificationsDigest(args[1:])
	case "retry":
		return cmdNotificationsRetry(args[1:])
	case "replay":
		return cmdNotificationsReplay(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "ERROR: notifications: unknown subcommand %q\n", args[0])
		return 1
	}
}

func cmdNotificationsTest(args []string) int {
	fs := flag.NewFlagSet("notifications test", flag.ExitOnError)
	profileName := fs.String("profile", "", "Notification profile")
	destination := fs.String("destination", "", "Test one destination")
	failed := fs.Bool("fail", false, "Send a test failure instead of a success")
	stateDir := fs.String("state-dir", globalJournalDir, "Journal state directory")
	fs.Parse(args)
	if len(globalConfigPaths) == 0 {
		fmt.Fprintln(os.Stderr, "ERROR: notifications test: config file required")
		return 1
	}
	cfg, err := config.LoadConfig(globalConfigPaths...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: notifications test: %v\n", err)
		return 1
	}
	name := *profileName
	if name == "" && cfg.Defaults != nil {
		name = cfg.Defaults.Notifications
	}
	if name == "" {
		fmt.Fprintln(os.Stderr, "ERROR: notifications test: --profile is required")
		return 1
	}
	profile, ok := cfg.NotificationProfiles[name]
	if !ok {
		fmt.Fprintf(os.Stderr, "ERROR: notifications test: profile %q not found\n", name)
		return 1
	}
	journalCfg := globalJournalConfig
	journalCfg.StateDir = *stateDir
	profile.ProfileName = name
	if *destination != "" {
		if err := notification.TestDestination(context.Background(), journalCfg, &profile, *destination, *failed); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: notifications test: %v\n", err)
			return 1
		}
	} else if err := notification.TestWithStatus(context.Background(), journalCfg, &profile, *failed); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: notifications test: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stdout, "Notification test sent using profile %s\n", name)
	return 0
}

func cmdNotificationsList(args []string) int {
	fs := flag.NewFlagSet("notifications list", flag.ExitOnError)
	fs.Parse(args)
	if len(globalConfigPaths) == 0 {
		fmt.Fprintln(os.Stderr, "ERROR: notifications list: config file required")
		return 1
	}
	cfg, err := config.LoadConfig(globalConfigPaths...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: notifications list: %v\n", err)
		return 1
	}
	names := make([]string, 0, len(cfg.NotificationProfiles))
	for name := range cfg.NotificationProfiles {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		fmt.Fprintln(os.Stdout, "No notification profiles found")
		return 0
	}
	for _, name := range names {
		fmt.Fprintln(os.Stdout, name)
	}
	return 0
}

func cmdNotificationsDigest(args []string) int {
	fs := flag.NewFlagSet("notifications digest", flag.ExitOnError)
	profileName := fs.String("profile", "", "Notification profile (default: all profiles with digest destinations)")
	destination := fs.String("destination", "", "Preview one digest destination by name")
	stateDir := fs.String("state-dir", globalJournalDir, "Journal state directory")
	fs.Parse(args)
	if len(globalConfigPaths) == 0 {
		fmt.Fprintln(os.Stderr, "ERROR: notifications digest: config file required")
		return 1
	}
	cfg, err := config.LoadConfig(globalConfigPaths...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: notifications digest: %v\n", err)
		return 1
	}
	var profiles []*config.NotificationConfig
	if *profileName != "" {
		profile, ok := cfg.NotificationProfiles[*profileName]
		if !ok {
			fmt.Fprintf(os.Stderr, "ERROR: notifications digest: profile %q not found\n", *profileName)
			return 1
		}
		profile.ProfileName = *profileName
		profiles = append(profiles, &profile)
	} else {
		names := make([]string, 0, len(cfg.NotificationProfiles))
		for name := range cfg.NotificationProfiles {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			profile := cfg.NotificationProfiles[name]
			profile.ProfileName = name
			profiles = append(profiles, &profile)
		}
	}
	journalCfg := globalJournalConfig
	journalCfg.StateDir = *stateDir
	previews, err := notification.PreviewDigests(context.Background(), journalCfg, profiles, *destination)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: notifications digest: %v\n", err)
		return 1
	}
	if len(previews) == 0 {
		fmt.Fprintln(os.Stdout, "No digest destinations configured")
		return 0
	}
	for _, p := range previews {
		fmt.Fprintf(os.Stdout, "DIGEST %s/%s (profile %s)\n", p.Channel, p.Destination, p.Profile)
		fmt.Fprintf(os.Stdout, "  schedule: every %s, window %s, send when %s\n", p.Interval, p.Since, p.SendWhen)
		fmt.Fprintf(os.Stdout, "  window: %s to %s\n", p.WindowStart.Format(time.RFC3339), p.WindowEnd.Format(time.RFC3339))
		if p.WillSend {
			fmt.Fprintf(os.Stdout, "  would send now: yes (%s; %d events, %d problems)\n", p.WillSendReason, p.EventCount, p.ProblemCount)
		} else {
			fmt.Fprintf(os.Stdout, "  would send now: no (%s; %d events, %d problems)\n", p.WillSendReason, p.EventCount, p.ProblemCount)
		}
		if p.Summary != "" {
			fmt.Fprintf(os.Stdout, "  ---\n%s\n  ---\n", p.Summary)
		}
	}
	return 0
}

func cmdNotificationsRetry(args []string) int {
	fs := flag.NewFlagSet("notifications retry", flag.ExitOnError)
	stateDir := fs.String("state-dir", globalJournalDir, "Journal state directory")
	fs.Parse(args)
	if len(fs.Args()) != 1 {
		fmt.Fprintln(os.Stderr, "ERROR: notifications retry: delivery ID required")
		return 1
	}
	if err := license.AllowNotifications(); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: notifications retry: %v\n", err)
		return 1
	}
	id, err := strconv.ParseInt(fs.Arg(0), 10, 64)
	if err != nil || id < 1 {
		fmt.Fprintln(os.Stderr, "ERROR: notifications retry: invalid delivery ID")
		return 1
	}
	journalCfg := globalJournalConfig
	journalCfg.StateDir = *stateDir
	store, err := journal.OpenConfig(journalCfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: notifications retry: %v\n", err)
		return 1
	}
	defer store.Close()
	if err := store.RetryNotification(context.Background(), id, time.Now().UTC()); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: notifications retry: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stdout, "Notification delivery %d queued for retry\n", id)
	return 0
}

func cmdNotificationsReplay(args []string) int {
	fs := flag.NewFlagSet("notifications replay", flag.ExitOnError)
	stateDir := fs.String("state-dir", globalJournalDir, "Journal state directory")
	fs.Parse(args)
	if len(fs.Args()) != 1 {
		fmt.Fprintln(os.Stderr, "ERROR: notifications replay: event ID required")
		return 1
	}
	if err := license.AllowNotifications(); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: notifications replay: %v\n", err)
		return 1
	}
	journalCfg := globalJournalConfig
	journalCfg.StateDir = *stateDir
	store, err := journal.OpenConfig(journalCfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: notifications replay: %v\n", err)
		return 1
	}
	defer store.Close()
	eventKey, err := store.ReplayNotificationEvent(context.Background(), fs.Arg(0), time.Now().UTC())
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: notifications replay: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stdout, "Notification event replayed as %s\n", eventKey)
	return 0
}

func cmdNotificationsHistory(args []string) int {
	fs := flag.NewFlagSet("notifications history", flag.ExitOnError)
	stateDir := fs.String("state-dir", globalJournalDir, "Journal state directory")
	limit := fs.Int("limit", 100, "Maximum deliveries to show")
	format := fs.String("format", "text", "Output format (text|json)")
	decision := fs.String("decision", "", "Filter by decision (selected|suppressed)")
	reason := fs.String("reason", "", "Filter by suppression reason")
	channel := fs.String("channel", "", "Filter by provider channel")
	job := fs.String("job", "", "Filter by job name")
	eventType := fs.String("event", "", "Filter by event type")
	status := fs.String("status", "", "Filter by delivery status")
	fs.Parse(args)
	if *limit <= 0 {
		fmt.Fprintln(os.Stderr, "ERROR: notifications history: --limit must be positive")
		return 1
	}
	if *format != "text" && *format != "json" {
		fmt.Fprintf(os.Stderr, "ERROR: notifications history: unsupported format %q\n", *format)
		return 1
	}
	journalCfg := globalJournalConfig
	journalCfg.StateDir = *stateDir
	store, err := journal.OpenConfig(journalCfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: notifications history: %v\n", err)
		return 1
	}
	defer store.Close()
	history, err := store.NotificationHistoryFiltered(context.Background(), journal.NotificationHistoryFilter{
		Limit: *limit, Decision: *decision, Reason: *reason, Channel: *channel,
		JobName: *job, EventType: *eventType, DeliveryStatus: *status,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: notifications history: %v\n", err)
		return 1
	}
	if *format == "json" {
		data, err := json.MarshalIndent(history, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: notifications history: %v\n", err)
			return 1
		}
		fmt.Fprintln(os.Stdout, string(data))
		return 0
	}
	if len(history) == 0 {
		fmt.Fprintln(os.Stdout, "No notification history found")
		return 0
	}
	for _, item := range history {
		fmt.Fprintf(os.Stdout, "%d %s %s %s %s %s attempts=%d", item.ID, item.OccurredAt.Format(time.RFC3339), item.EventKey, item.Type, item.Channel, item.DeliveryStatus, item.AttemptCount)
		if item.LastError != "" {
			fmt.Fprintf(os.Stdout, " error=%q", item.LastError)
		}
		if !item.NextAttemptAt.IsZero() && (item.DeliveryStatus == "failed" || item.DeliveryStatus == "queued") {
			fmt.Fprintf(os.Stdout, " next=%s", item.NextAttemptAt.Format(time.RFC3339))
		}
		fmt.Fprintln(os.Stdout)
	}
	return 0
}
