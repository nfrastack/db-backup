// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package notification

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/database/common"
	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/license"
	"github.com/nfrastack/db-backup/internal/log"
)

func Allows(profile *config.NotificationConfig, eventType string) bool {
	if profile == nil {
		return false
	}
	if license.Edition() == "community" && !communityEventAllowed(eventType) {
		return false
	}
	if len(profile.Events) == 0 {
		switch eventType {
		case journal.EventRunSucceeded, journal.EventRunFailed:
			return true
		default:
			return false
		}
	}
	for _, allowed := range profile.Events {
		if strings.EqualFold(strings.TrimSpace(allowed), "all") {
			return true
		}
		for _, name := range expandEventName(allowed) {
			if name == eventType {
				return true
			}
		}
	}
	return false
}

func EmitRun(ctx context.Context, journalCfg journal.Config, job config.JobConfig, runID, eventType, status, category, message string) error {
	return EmitRunResult(ctx, journalCfg, job, runID, eventType, status, category, message, RunStats{})
}

type RunStats struct {
	Bytes    int64
	RawBytes int64
	NextRun  string
}

func EmitRunResult(ctx context.Context, journalCfg journal.Config, job config.JobConfig, runID, eventType, status, category, message string, stats RunStats) error {
	if job.NotificationCfg == nil {
		return nil
	}
	severity := "info"
	payload := map[string]any{}
	if stats.Bytes > 0 {
		payload["size_bytes"] = stats.Bytes
	}
	if stats.RawBytes > 0 {
		payload["raw_bytes"] = stats.RawBytes
	}
	if stats.NextRun != "" {
		payload["next_run"] = stats.NextRun
	}
	if eventType == journal.EventRunFailed {
		severity = "error"
		if category != "" {
			payload["category"] = category
		}
		if message != "" {
			payload["message"] = strings.ReplaceAll(strings.TrimSpace(message), "\n", " ")
		}
	}
	enrichRunPayload(ctx, journalCfg, runID, eventType, payload)
	return Emit(ctx, journalCfg, job.NotificationCfg, journal.NotificationEvent{
		Key: runID + ":" + strings.TrimPrefix(eventType, "run."), RunID: runID, Type: eventType, Severity: severity,
		JobName: job.Name, Engine: job.Type, Status: status, Payload: payload, OccurredAt: time.Now().UTC(),
	})
}

func enrichRunPayload(ctx context.Context, journalCfg journal.Config, runID, eventType string, payload map[string]any) {
	if payload == nil || runID == "" {
		return
	}
	switch eventType {
	case journal.EventRunStarted, journal.EventRunSucceeded, journal.EventRunFailed:
	default:
		return
	}
	store, err := journal.OpenConfig(journalCfg)
	if err != nil {
		return
	}
	defer store.Close()
	if run, err := store.Run(ctx, runID); err == nil {
		if run.JobRevision != "" {
			if _, ok := payload["job_revision"]; !ok {
				revision := run.JobRevision
				if len(revision) > 8 {
					revision = revision[:8]
				}
				payload["job_revision"] = revision
			}
		}
		if !run.StartedAt.IsZero() {
			payload["started_at"] = run.StartedAt.UTC().Format(time.RFC3339)
		}
		if !run.FinishedAt.IsZero() && run.FinishedAt.After(run.StartedAt) {
			elapsed := run.FinishedAt.Sub(run.StartedAt)
			payload["duration"] = formatRunDuration(elapsed)
			payload["duration_secs"] = int64(elapsed / time.Second)
		}
		if _, ok := payload["message"]; !ok && run.ErrorMessage != "" {
			payload["message"] = run.ErrorMessage
		}
		if _, ok := payload["category"]; !ok && run.ErrorCategory != "" {
			payload["category"] = run.ErrorCategory
		}
		if run.Attempt > 0 {
			if _, ok := payload["attempt"]; !ok {
				payload["attempt"] = run.Attempt
			}
		}
		if run.Trigger != "" {
			if _, ok := payload["trigger"]; !ok {
				payload["trigger"] = run.Trigger
			}
		}
	}
	if eventType != journal.EventRunFailed {
		return
	}
	tasks, err := store.FailedTaskEvents(ctx, runID)
	if err != nil || len(tasks) == 0 {
		return
	}
	first := tasks[0]
	if first.TaskName != "" {
		payload["failed_task"] = first.TaskName
	}
	if _, ok := payload["message"]; !ok && first.Message != "" {
		payload["message"] = first.Message
	} else if _, ok := payload["category"]; !ok && first.Category != "" {
		payload["category"] = first.Category
	}
	if len(tasks) > 1 {
		payload["failed_tasks"] = len(tasks)
	}
}

func formatRunDuration(d time.Duration) string {
	if d < time.Second {
		ms := int(d.Milliseconds())
		if ms < 1 {
			ms = 1
		}
		return fmt.Sprintf("%dms", ms)
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm%ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
}

func FormatDuration(totalSecs int64) string {
	if totalSecs < 0 {
		totalSecs = 0
	}
	return formatRunDuration(time.Duration(totalSecs) * time.Second)
}

func FieldShown(fields map[string]bool, key string) bool {
	if fields == nil {
		return true
	}
	if enabled, ok := fields[key]; ok {
		return enabled
	}
	return true
}

func DestinationFields(cfg map[string]any) map[string]bool {
	raw, ok := cfg["fields"].(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]bool, len(raw))
	for key, value := range raw {
		enabled, ok := value.(bool)
		if !ok {
			continue
		}
		out[key] = enabled
	}
	return out
}

func FormatBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d bytes", n)
	}
	if n < 1024*1024 {
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	}
	if n < 1024*1024*1024 {
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	}
	return fmt.Sprintf("%.1f GB", float64(n)/(1024*1024*1024))
}

func MarkdownDigestSummary(summary string) string {
	failedJob := regexp.MustCompile(`\bfailed\b`)
	lines := strings.Split(summary, "\n")
	for i, line := range lines {
		if line == "" || strings.HasPrefix(line, " ") {
			continue
		}
		mark := "✅"
		if failedJob.MatchString(line) {
			mark = "❌"
		}
		if name, rest, ok := strings.Cut(line, ": "); ok {
			lines[i] = mark + " **" + name + "**: " + rest
		} else {
			lines[i] = mark + " " + line
		}
	}
	return strings.Join(lines, "\n")
}

func PrefixDigestStatus(summary string) string {
	return prefixDigestLines(summary, "[OK]", "[FAIL]")
}

func PrefixDigestEmoji(summary string) string {
	return prefixDigestLines(summary, "✅", "❌")
}

func prefixDigestLines(summary, okMark, failMark string) string {
	failedJob := regexp.MustCompile(`\bfailed\b`)
	lines := strings.Split(summary, "\n")
	for i, line := range lines {
		if line == "" || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "[") || strings.HasPrefix(line, "✅") || strings.HasPrefix(line, "❌") {
			continue
		}
		if failedJob.MatchString(line) {
			lines[i] = failMark + " " + line
		} else {
			lines[i] = okMark + " " + line
		}
	}
	return strings.Join(lines, "\n")
}

func FormatWindow(since, until string) string {
	if since == "" || until == "" {
		return ""
	}
	start, err := time.Parse(time.RFC3339, since)
	if err != nil {
		return ""
	}
	end, err := time.Parse(time.RFC3339, until)
	if err != nil {
		return ""
	}
	const layout = "2006-01-02 15:04 MST"
	if start.Format("2006-01-02") == end.Format("2006-01-02") {
		return start.Local().Format("2006-01-02 15:04") + " to " + end.Local().Format("15:04 MST")
	}
	return start.Local().Format(layout) + " to " + end.Local().Format(layout)
}

func PayloadSize(payload map[string]any) int64 {
	switch v := payload["size_bytes"].(type) {
	case int:
		return int64(v)
	case int64:
		return v
	case float64:
		return int64(v)
	}
	return 0
}

func Emit(ctx context.Context, journalCfg journal.Config, profile *config.NotificationConfig, event journal.NotificationEvent) error {
	return emit(ctx, journalCfg, profile, event, false)
}

func Test(ctx context.Context, journalCfg journal.Config, profile *config.NotificationConfig) error {
	return TestWithStatus(ctx, journalCfg, profile, false)
}

func TestWithStatus(ctx context.Context, journalCfg journal.Config, profile *config.NotificationConfig, failed bool) error {
	if profile == nil || (profile.Webhook == nil && profile.SMTP == nil && len(profile.Destinations) == 0) {
		return errors.New("notification test requires at least one destination")
	}
	return emit(ctx, journalCfg, profile, testNotificationEvent(failed), true)
}

func TestDestination(ctx context.Context, journalCfg journal.Config, profile *config.NotificationConfig, name string, failed bool) error {
	if profile == nil {
		return errors.New("notification profile is required")
	}
	clone := *profile
	clone.Webhook = nil
	clone.SMTP = nil
	clone.Destinations = nil
	clone.Routing = nil
	switch name {
	case "webhook":
		if profile.Webhook == nil {
			return errors.New("webhook destination is not configured")
		}
		clone.Webhook = profile.Webhook
	case "smtp":
		if profile.SMTP == nil {
			return errors.New("smtp destination is not configured")
		}
		clone.SMTP = profile.SMTP
	default:
		cfg, exists := profile.Destinations[name]
		if !exists {
			return fmt.Errorf("notification destination %q is not configured", name)
		}
		providerType, _ := cfg["type"].(string)
		if SupporterDestinations == nil && !IsBuiltinProvider(providerType) {
			return fmt.Errorf("notification destination %q requires a Supporter license", name)
		}
		clean := make(map[string]any, len(cfg))
		for key, value := range cfg {
			switch key {
			case "enabled", "events", "quiet_hours", "dedupe", "cooldown", "rate_limit", "digest":
				continue
			}
			clean[key] = value
		}
		clone.Destinations = map[string]map[string]any{name: clean}
	}
	return emit(ctx, journalCfg, &clone, testNotificationEvent(failed), true)
}

func testNotificationEvent(failed bool) journal.NotificationEvent {
	now := time.Now()
	key := "notification-test:" + strconv.FormatInt(now.UnixNano(), 10)
	event := journal.NotificationEvent{
		Key: key, Type: journal.EventRunSucceeded, Severity: "info", JobName: "notification-test",
		RunID: fmt.Sprintf("test-%08x", uint32(now.UnixNano())), Status: journal.StatusSucceeded,
		Payload: map[string]any{"test": true}, OccurredAt: now.UTC(),
	}
	if failed {
		event.Type = journal.EventRunFailed
		event.Severity = "error"
		event.Status = journal.StatusFailed
		event.Payload = map[string]any{"test": true, "message": "test failure for preview", "category": "test"}
	}
	return event
}

var trailerPartA = []byte{0x64, 0x62, 0x2d, 0x62, 0x61, 0x63, 0x6b, 0x75, 0x70, 0x20, 0x2d}

var trailerPartB = []byte{0x20, 0x68, 0x74, 0x74, 0x70, 0x73, 0x3a, 0x2f, 0x2f, 0x6e}

var trailerPartC = []byte{0x66, 0x72, 0x61, 0x73, 0x74, 0x61, 0x63, 0x6b, 0x2e, 0x63, 0x6f, 0x6d, 0x2f, 0x64, 0x62, 0x2d, 0x62, 0x61, 0x63, 0x6b, 0x75, 0x70}

func trailerText() string {
	assembled := make([]byte, 0, len(trailerPartA)+len(trailerPartB)+len(trailerPartC))
	assembled = append(assembled, trailerPartA...)
	assembled = append(assembled, trailerPartB...)
	assembled = append(assembled, trailerPartC...)
	return string(assembled)
}

func TrailerText(force bool) string {
	if license.Edition() != "community" && !force {
		return ""
	}
	return trailerText()
}

func notificationHost() string {
	host, _ := os.Hostname()
	if name := strings.TrimSpace(os.Getenv("CONTAINER_NAME")); name != "" {
		return name
	}
	return strings.TrimSpace(host)
}

func eventLogFields(event journal.NotificationEvent) []any {
	fields := []any{"run_id", event.RunID, "event_type", event.Type}
	if event.TaskID != "" {
		fields = append(fields, "task_id", event.TaskID)
	}
	return fields
}

func itemLogFields(item journal.Notification) []any {
	fields := []any{"run_id", item.RunID, "event_type", item.Type}
	if item.TaskID != "" {
		fields = append(fields, "task_id", item.TaskID)
	}
	return fields
}

var skippedDestinationProfiles = struct {
	mu   sync.Mutex
	seen map[string]bool
}{seen: map[string]bool{}}

func profileDisplayName(profile *config.NotificationConfig) string {
	if profile != nil && profile.ProfileName != "" {
		return profile.ProfileName
	}
	return "(unnamed)"
}

var legacyDigestEmitWarned = struct {
	mu   sync.Mutex
	seen map[string]bool
}{seen: map[string]bool{}}

func warnLegacyDigestCommunityEmit(profile *config.NotificationConfig) {
	name := profileDisplayName(profile)
	legacyDigestEmitWarned.mu.Lock()
	defer legacyDigestEmitWarned.mu.Unlock()
	if legacyDigestEmitWarned.seen[name] {
		return
	}
	legacyDigestEmitWarned.seen[name] = true
	log.Warn("notifications", "skipping profile digest on community: digests require a Supporter license", "profile", name)
}

func profileNameOfEmit(profile *config.NotificationConfig) string {
	return profileDisplayName(profile)
}

func warnSkippedDestinations(profile *config.NotificationConfig) {
	name := "(unnamed)"
	if profile != nil && profile.ProfileName != "" {
		name = profile.ProfileName
	}
	skippedDestinationProfiles.mu.Lock()
	defer skippedDestinationProfiles.mu.Unlock()
	if skippedDestinationProfiles.seen[name] {
		return
	}
	skippedDestinationProfiles.seen[name] = true
	log.Warn("notifications", "skipping supporter-only destinations on community: upgrade for named destinations, routing, and digests", "profile", name)
}

func emit(ctx context.Context, journalCfg journal.Config, profile *config.NotificationConfig, event journal.NotificationEvent, force bool) error {
	if profile == nil {
		return nil
	}
	if event.Payload == nil {
		event.Payload = map[string]any{}
	}
	if _, ok := event.Payload["host"]; !ok {
		if host := notificationHost(); host != "" {
			event.Payload["host"] = host
		}
	}
	if profile != nil && profile.ProfileName != "" {
		if _, ok := event.Payload["profile"]; !ok {
			event.Payload["profile"] = profile.ProfileName
		}
	}
	profileDisabled := profile != nil && profile.Enabled != nil && !*profile.Enabled
	eventSuppressed := profileDisabled || !force && !Allows(profile, event.Type)
	if profileDisabled {
		log.Debug("notifications", "profile disabled", eventLogFields(event)...)
	} else if eventSuppressed {
		log.Debug("notifications", "event filtered", eventLogFields(event)...)
	}
	maxAttempts, staleAfter, err := deliveryPolicy(profile)
	if err != nil {
		return err
	}
	destinations := make([]journal.NotificationDestination, 0, 2)
	if profile.Webhook != nil {
		destinations = append(destinations, journal.NotificationDestination{Channel: "webhook", Key: "webhook", DedupeKey: event.Key + ":webhook"})
	}
	if profile.SMTP != nil {
		destinations = append(destinations, journal.NotificationDestination{Channel: "smtp", Key: "smtp", DedupeKey: event.Key + ":smtp"})
	}
	var store *journal.Store
	legacySchedule, legacyConfigured, legacyErr := legacyDigestSchedule(profile)
	if legacyErr != nil {
		log.Warn("notifications", "profile digest ignored: invalid digest block", "profile", profileNameOfEmit(profile), "error", legacyErr.Error())
		legacyConfigured = false
	}
	if legacyConfigured && license.Edition() == "community" {
		warnLegacyDigestCommunityEmit(profile)
		legacyConfigured = false
	}
	if len(profile.Destinations) > 0 {
		if SupporterDestinations != nil {
			store, err = journal.OpenConfig(journalCfg)
			if err != nil {
				return err
			}
			extra, err := SupporterDestinations(ctx, profile, event, store)
			if err != nil {
				store.Close()
				return err
			}
			destinations = append(destinations, extra...)
		} else {
			destinations = append(destinations, builtinDestinations(profile, event)...)
		}
	}
	if eventSuppressed {
		for i := range destinations {
			destinations[i].Suppressed = true
			if profileDisabled {
				destinations[i].Reason = "disabled"
			} else {
				destinations[i].Reason = "event_filter"
			}
		}
	}
	if len(destinations) == 0 {
		if store != nil {
			store.Close()
		}
		return nil
	}
	if legacyConfigured && digestEligibleEvent(event) {
		if store == nil {
			store, err = journal.OpenConfig(journalCfg)
			if err != nil {
				return err
			}
		}
		now := time.Now().UTC()
		for i := range destinations {
			destination := &destinations[i]
			var channel string
			switch {
			case destination.Channel == "smtp" && destination.Key == "smtp" && profile.SMTP != nil:
				channel = "smtp"
			case destination.Channel == "webhook" && destination.Key == "webhook" && profile.Webhook != nil:
				channel = "webhook"
			default:
				continue
			}
			if err := store.EnsureDigestState(ctx, channel, destination.Key, now.Add(legacySchedule.interval)); err != nil {
				return err
			}
			destination.Digest = true
		}
	}
	if store == nil {
		store, err = journal.OpenConfig(journalCfg)
		if err != nil {
			return err
		}
	}
	defer store.Close()
	if err := store.EnqueueNotification(ctx, event, destinations); err != nil {
		logFields1 := append(eventLogFields(event), "error", err.Error())
		log.Warn("notifications", "event enqueue failed", logFields1...)
		return err
	}
	recovered, err := store.RecoverStaleNotificationsForJob(ctx, event.JobName, time.Now().Add(-staleAfter), maxAttempts)
	if err != nil {
		log.Warn("notifications", "stale delivery recovery failed", "error", err.Error())
		return err
	}
	if recovered > 0 {
		log.Warn("notifications", "recovered interrupted deliveries", "count", recovered)
	}
	logFields2 := append(eventLogFields(event), "destinations", len(destinations))
	log.Debug("notifications", "event enqueued", logFields2...)
	if eventSuppressed {
		return nil
	}
	var immediateErrors []error
	due, err := store.DueNotifications(ctx, time.Now().Add(time.Second), 1000)
	if err != nil {
		immediateErrors = append(immediateErrors, err)
	} else {
		for _, item := range due {
			if item.EventKey != event.Key {
				continue
			}
			var deliveryErr error
			switch item.Channel {
			case "webhook":
				if _, ok := profile.Destinations[item.DestinationKey]; ok {
					deliveryErr = deliverProvider(ctx, store, profile, item)
				} else {
					deliveryErr = deliverWebhook(ctx, store, profile, item)
				}
			case "smtp":
				if _, ok := profile.Destinations[item.DestinationKey]; ok {
					deliveryErr = deliverProvider(ctx, store, profile, item)
				} else {
					deliveryErr = deliverSMTP(ctx, store, profile, item)
				}
			default:
				deliveryErr = deliverProvider(ctx, store, profile, item)
			}
			if deliveryErr != nil {
				immediateErrors = append(immediateErrors, deliveryErr)
			}
		}
	}
	return errors.Join(immediateErrors...)
}

func deliverWebhook(ctx context.Context, store *journal.Store, profile *config.NotificationConfig, item journal.Notification) error {
	return deliver(ctx, store, profile, item, "webhook", func() error {
		return SendWebhook(ctx, profile.Webhook, item)
	})
}

func deliverSMTP(ctx context.Context, store *journal.Store, profile *config.NotificationConfig, item journal.Notification) error {
	return deliver(ctx, store, profile, item, "smtp", func() error {
		return SendSMTP(ctx, profile.SMTP, item)
	})
}

func deliverProvider(ctx context.Context, store *journal.Store, profile *config.NotificationConfig, item journal.Notification) error {
	return deliver(ctx, store, profile, item, item.Channel, func() error {
		cfg, exists := profile.Destinations[item.DestinationKey]
		if !exists {
			return fmt.Errorf("notification destination %q is not configured", item.DestinationKey)
		}
		return SendProvider(ctx, item.Channel, cfg, item)
	})
}

func deliver(ctx context.Context, store *journal.Store, profile *config.NotificationConfig, item journal.Notification, channel string, send func() error) error {
	maxAttempts, _, err := deliveryPolicy(profile)
	if err != nil {
		return err
	}
	attempt, err := store.StartNotificationAttempt(ctx, item.ID)
	if err != nil {
		logFields3 := append(itemLogFields(item), "channel", channel, "error", err.Error())
		log.Warn("notifications", "delivery claim failed", logFields3...)
		return err
	}
	started := time.Now()
	logFields4 := append(itemLogFields(item), "channel", channel, "attempt", attempt)
	log.Debug("notifications", "delivery started", logFields4...)
	sendErr := send()
	if sendErr == nil {
		if err := store.FinishNotificationAttempt(ctx, item.ID, attempt, "sent", "", time.Since(started), time.Time{}); err != nil {
			logFields5 := append(itemLogFields(item), "channel", channel, "error", err.Error())
			log.Warn("notifications", "delivery result persistence failed", logFields5...)
			return err
		}
		logFields6 := append(itemLogFields(item), "channel", channel, "attempt", attempt)
		log.Debug("notifications", "delivery sent", logFields6...)
		return nil
	}
	message := strings.ReplaceAll(strings.TrimSpace(sendErr.Error()), "\n", " ")
	status := "failed"
	nextAttemptAt := retryAt(attempt, time.Now())
	if attempt >= maxAttempts {
		status = "dead"
		nextAttemptAt = time.Time{}
	}
	finishErr := store.FinishNotificationAttempt(ctx, item.ID, attempt, status, message, time.Since(started), nextAttemptAt)
	if finishErr != nil {
		logFields7 := append(itemLogFields(item), "channel", channel, "error", finishErr.Error())
		log.Warn("notifications", "delivery failure persistence failed", logFields7...)
		return errors.Join(sendErr, finishErr)
	}
	logFields8 := append(itemLogFields(item), "channel", channel, "attempt", attempt, "status", status, "error", message)
	log.Warn("notifications", "delivery failed", logFields8...)
	return sendErr
}

func deliveryPolicy(profile *config.NotificationConfig) (int, time.Duration, error) {
	maxAttempts := 10
	staleAfter := 5 * time.Minute
	if profile == nil || profile.Delivery == nil {
		return maxAttempts, staleAfter, nil
	}
	if profile.Delivery.MaxAttempts > 0 {
		maxAttempts = profile.Delivery.MaxAttempts
	}
	if profile.Delivery.StaleAfter != "" {
		parsed, err := time.ParseDuration(profile.Delivery.StaleAfter)
		if err != nil || parsed <= 0 {
			return 0, 0, fmt.Errorf("notification delivery stale_after must be a positive duration")
		}
		staleAfter = parsed
	}
	return maxAttempts, staleAfter, nil
}

func retryAt(attempt int, now time.Time) time.Time {
	if attempt < 1 {
		attempt = 1
	}
	delay := 30 * time.Second
	for i := 1; i < attempt && delay < time.Hour; i++ {
		delay *= 2
	}
	if delay > time.Hour {
		delay = time.Hour
	}
	jitter := time.Duration(rand.Int64N(int64(delay)/5 + 1))
	return now.Add(delay + jitter)
}

func SendWebhook(ctx context.Context, cfg *config.WebhookConfig, item journal.Notification) error {
	client, err := common.HTTPClient(cfgTLS(cfg), 10*time.Second)
	if err != nil {
		return fmt.Errorf("build webhook TLS client: %w", err)
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
			return errors.New("cross-origin webhook redirect rejected")
		}
		return nil
	}
	return sendWebhookWithClient(ctx, cfg, item, client)
}

func cfgTLS(cfg *config.WebhookConfig) *config.TLSConfig {
	if cfg == nil {
		return nil
	}
	return cfg.TLS
}

func digestCounts(payload map[string]any) (count, problems int) {
	switch v := payload["count"].(type) {
	case int:
		count = v
	case int64:
		count = int(v)
	case float64:
		count = int(v)
	}
	switch v := payload["problems"].(type) {
	case int:
		problems = v
	case int64:
		problems = int(v)
	case float64:
		problems = int(v)
	}
	return count, problems
}

func trailerForTest(isTest bool) string {
	if trailer := TrailerText(false); trailer != "" {
		return trailer
	}
	if isTest {
		return TrailerText(true)
	}
	return ""
}

func sendWebhookWithClient(ctx context.Context, cfg *config.WebhookConfig, item journal.Notification, client *http.Client) error {
	if cfg == nil || cfg.URL == "" {
		return errors.New("webhook url is required")
	}
	rawURL, err := config.ResolveSecret(cfg.URL)
	if err != nil {
		return fmt.Errorf("resolve webhook url: %w", err)
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return errors.New("webhook url must use http or https")
	}
	secret := ""
	if cfg.Secret != "" {
		secret, err = config.ResolveSecret(cfg.Secret)
		if err != nil {
			return fmt.Errorf("resolve webhook secret: %w", err)
		}
	}
	if secret == "" {
		return errors.New("webhook secret is required")
	}
	var meta struct {
		Host    string `json:"host"`
		Profile string `json:"profile"`
		Test    bool   `json:"test"`
	}
	_ = json.Unmarshal([]byte(item.PayloadJSON), &meta)
	rawPayload := json.RawMessage(item.PayloadJSON)
	if license.Edition() == "community" {
		rawPayload = json.RawMessage("{}")
	}
	payload := webhookPayload{
		SchemaVersion: 1,
		EventID:       item.EventKey,
		Type:          item.Type,
		OccurredAt:    item.OccurredAt,
		Severity:      item.Severity,
		RunID:         item.RunID,
		JobName:       item.JobName,
		Engine:        item.Engine,
		Status:        item.Status,
		TaskID:        item.TaskID,
		TaskSeq:       item.TaskSeq,
		TaskKind:      item.TaskKind,
		TaskName:      item.TaskName,
		Hostname:      meta.Host,
		Profile:       meta.Profile,
		Channel:       item.Channel,
		Destination:   item.DestinationKey,
		Footer:        trailerForTest(meta.Test),
		Payload:       rawPayload,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal webhook payload: %w", err)
	}
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	signature := signWebhook(secret, timestamp, item.EventKey, body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, parsed.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "nfrastack/db-backup/1")
	req.Header.Set("X-DBB-Event-Id", item.EventKey)
	req.Header.Set("X-DBB-Timestamp", timestamp)
	req.Header.Set("X-DBB-Signature", signature)
	started := time.Now()
	var trace *HTTPTrace
	if TraceEnabled() {
		var tctx context.Context
		tctx, trace = TraceContext(ctx)
		ctx = tctx
	}
	resp, err := client.Do(req.WithContext(ctx))
	if err != nil {
		fields := []any{"method", req.Method, "url", parsed.Host + parsed.EscapedPath(), "duration_ms", time.Since(started).Milliseconds()}
		if trace != nil {
			fields = append(fields, trace.Fields()...)
		}
		if urlErr, ok := err.(*url.Error); ok {
			fields = append(fields, "error", urlErr.Err.Error())
			log.Trace("notifications", "delivery request failed", fields...)
			return errors.New(urlErr.Err.Error())
		}
		fields = append(fields, "error", err.Error())
		log.Trace("notifications", "delivery request failed", fields...)
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		fields := []any{"method", req.Method, "url", parsed.Host + parsed.EscapedPath(), "status", resp.StatusCode}
		if trace != nil {
			fields = append(fields, trace.Fields()...)
		}
		log.Trace("notifications", "delivery request rejected", fields...)
		return fmt.Errorf("webhook returned %s", resp.Status)
	}
	fields := []any{"method", req.Method, "url", parsed.Host + parsed.EscapedPath(), "status", resp.StatusCode}
	if trace != nil {
		fields = append(fields, trace.Fields()...)
	}
	log.Trace("notifications", "delivery request ok", fields...)
	return nil
}

type webhookPayload struct {
	SchemaVersion int             `json:"schema_version"`
	EventID       string          `json:"event_id"`
	Type          string          `json:"type"`
	OccurredAt    time.Time       `json:"occurred_at"`
	Severity      string          `json:"severity"`
	RunID         string          `json:"run_id"`
	JobName       string          `json:"job_name"`
	Engine        string          `json:"engine"`
	Status        string          `json:"status"`
	TaskID        string          `json:"task_id"`
	TaskSeq       int             `json:"task_seq"`
	TaskKind      string          `json:"task_kind"`
	TaskName      string          `json:"task_name"`
	Hostname      string          `json:"hostname"`
	Profile       string          `json:"profile"`
	Channel       string          `json:"channel"`
	Destination   string          `json:"destination"`
	Footer        string          `json:"footer,omitempty"`
	Payload       json.RawMessage `json:"payload"`
}

func signWebhook(secret, timestamp, eventID string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write([]byte(eventID))
	mac.Write([]byte("."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}
