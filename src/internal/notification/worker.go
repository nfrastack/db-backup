// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package notification

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/license"
	"github.com/nfrastack/db-backup/internal/log"
)

type ProfileResolver func(jobName string) *config.NotificationConfig

type DestinationResolver func(channel, destinationKey string) *config.NotificationConfig

func Drain(ctx context.Context, journalCfg journal.Config, resolver ProfileResolver, limit int, destinationResolvers ...DestinationResolver) (int, error) {
	if resolver == nil {
		return 0, errors.New("notification profile resolver is required")
	}
	store, err := journal.OpenConfig(journalCfg)
	if err != nil {
		return 0, err
	}
	defer store.Close()
	recovered, err := store.RecoverStaleNotificationsWithPolicy(ctx, time.Now().Add(-5*time.Minute), 10, func(jobName string) (time.Time, int) {
		profile := resolver(jobName)
		if profile == nil {
			return time.Time{}, 10
		}
		maxAttempts, staleAfter, err := deliveryPolicy(profile)
		if err != nil {
			return time.Time{}, 10
		}
		return time.Now().Add(-staleAfter), maxAttempts
	})
	if err != nil {
		return 0, err
	}
	if recovered > 0 {
		log.Warn("notifications", "worker recovered interrupted deliveries", "count", recovered)
	}
	var destinationResolver DestinationResolver
	if len(destinationResolvers) > 0 {
		destinationResolver = destinationResolvers[0]
	}
	if destinationResolver != nil {
		if err := flushDigests(ctx, store, destinationResolver, limit); err != nil {
			return 0, err
		}
	}
	due, err := store.DueNotifications(ctx, time.Now(), limit)
	if err != nil {
		return 0, err
	}
	delivered := 0
	var deliveryErrors []error
	for _, item := range due {
		profile := resolver(item.JobName)
		if profile == nil && destinationResolver != nil {
			profile = destinationResolver(item.Channel, item.DestinationKey)
		}
		if profile == nil {
			continue
		}
		var deliveryErr error
		handled := true
		switch item.Channel {
		case "webhook":
			if _, ok := profile.Destinations[item.DestinationKey]; ok {
				deliveryErr = deliverProvider(ctx, store, profile, item)
			} else if profile.Webhook != nil {
				deliveryErr = deliverWebhook(ctx, store, profile, item)
			} else {
				handled = false
			}
		case "smtp":
			if _, ok := profile.Destinations[item.DestinationKey]; ok {
				deliveryErr = deliverProvider(ctx, store, profile, item)
			} else if profile.SMTP != nil {
				deliveryErr = deliverSMTP(ctx, store, profile, item)
			} else {
				handled = false
			}
		default:
			deliveryErr = deliverProvider(ctx, store, profile, item)
		}
		if !handled {
			continue
		}
		if deliveryErr != nil {
			deliveryErrors = append(deliveryErrors, deliveryErr)
			continue
		}
		delivered++
	}
	return delivered, errors.Join(deliveryErrors...)
}

func flushDigests(ctx context.Context, store *journal.Store, resolver DestinationResolver, limit int) error {
	batches, err := store.DueDigestBatches(ctx, time.Now(), limit)
	if err != nil {
		return err
	}
	for _, batch := range batches {
		profile := resolver(batch.Channel, batch.DestinationKey)
		if profile == nil {
			continue
		}
		destCfg := profile.Destinations[batch.DestinationKey]
		schedule, configured, err := configuredDigest(destCfg)
		if err != nil {
			return err
		}
		if !configured {
			schedule, configured, err = legacyDigestSchedule(profile)
			if err != nil {
				return err
			}
			if configured {
				destCfg = map[string]any{"digest": profile.Digest}
			}
		}
		if !configured {
			continue
		}
		now := time.Now().UTC()
		state, err := store.DigestState(ctx, batch.Channel, batch.DestinationKey)
		if err != nil {
			return err
		}
		since := digestSince(schedule, state, now)
		events, err := store.DigestEvents(ctx, batch.Channel, batch.DestinationKey, since)
		if err != nil {
			return err
		}
		events = digestRunEvents(events, schedule.tasks)
		problems := 0
		for _, event := range events {
			if event.Status == journal.StatusFailed || event.Severity == "error" || event.Severity == "critical" {
				problems++
			}
		}
		send := schedule.sendWhen == "always" || schedule.sendWhen == "activity" && len(events) > 0 || schedule.sendWhen == "problems" && problems > 0
		if !send {
			if err := store.DeferDigestState(ctx, batch.Channel, batch.DestinationKey, now.Add(schedule.interval)); err != nil {
				return err
			}
			continue
		}
		summary, err := renderDigestSummary(destCfg, events, since, now)
		if err != nil {
			return err
		}
		eventKey, _, err := store.CreateDigestBatch(ctx, batch.Channel, batch.DestinationKey, now, since, schedule.sendWhen == "always", summary, schedule.tasks, summary != "")
		if err != nil {
			return err
		}
		if eventKey != "" {
			if err := store.UpdateDigestState(ctx, batch.Channel, batch.DestinationKey, now, now.Add(schedule.interval)); err != nil {
				return err
			}
		}
	}
	return nil
}

func renderDigestSummary(cfg map[string]any, events []journal.DigestEvent, since, until time.Time) (string, error) {
	digest, _ := cfg["digest"].(map[string]any)
	raw, _ := digest["template"].(string)
	if raw == "" {
		return "", nil
	}
	messageTemplate, err := template.New("digest").Option("missingkey=error").Funcs(template.FuncMap{
		"json": func(value any) (string, error) {
			data, err := json.Marshal(value)
			return string(data), err
		},
	}).Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse digest template: %w", err)
	}
	problems := 0
	count := 0
	values := make([]map[string]any, 0, len(events))
	for _, event := range events {
		if !strings.HasSuffix(event.EventType, ".started") {
			count++
		}
		payload := map[string]any{}
		if json.Unmarshal([]byte(event.PayloadJSON), &payload) != nil {
			payload = map[string]any{}
		}
		if event.Status == journal.StatusFailed || event.Severity == "error" || event.Severity == "critical" {
			problems++
		}
		value := map[string]any{
			"JobName": event.JobName, "Type": event.EventType, "Severity": event.Severity,
			"Status": event.Status, "TaskName": event.TaskName, "RunID": event.RunID, "OccurredAt": event.OccurredAt,
			"Payload": payload, "Category": payload["category"], "Message": payload["message"],
		}
		values = append(values, value)
	}
	data := map[string]any{
		"Count": count, "Problems": problems, "Since": since, "Until": until,
		"Events": values, "Text": PrefixDigestEmoji(journal.SummarizeDigest(events)),
	}
	var rendered bytes.Buffer
	if err := messageTemplate.Execute(&rendered, data); err != nil {
		return "", fmt.Errorf("render digest template: %w", err)
	}
	seen := map[string]bool{}
	seenRuns := map[string]bool{}
	var jobs []string
	var total, runs int64
	for _, value := range values {
		if name, _ := value["JobName"].(string); name != "" && !seen[name] {
			seen[name] = true
			jobs = append(jobs, name)
		}
		if payload, ok := value["Payload"].(map[string]any); ok {
			total += PayloadSize(payload)
		}
		if runID, _ := value["RunID"].(string); runID != "" && !seenRuns[runID] {
			seenRuns[runID] = true
			runs++
		}
	}
	overlay := map[string]string{}
	overlayDigestPlaceholders(overlay, jobs, total, int64(len(events)), int64(problems), runs)
	return ExpandPlaceholders(rendered.String(), "", overlay), nil
}

type digestSchedule struct {
	interval time.Duration
	since    string
	sendWhen string
	tasks    bool
}

func configuredDigest(cfg map[string]any) (digestSchedule, bool, error) {
	digest, ok := cfg["digest"].(map[string]any)
	if !ok {
		return digestSchedule{}, false, nil
	}
	rawInterval, _ := digest["interval"].(string)
	interval, err := time.ParseDuration(rawInterval)
	if err != nil || interval <= 0 {
		return digestSchedule{}, false, errors.New("digest interval must be a positive duration")
	}
	since, _ := digest["since"].(string)
	if since == "" {
		since = "last_digest"
	}
	sendWhen, _ := digest["send_when"].(string)
	if sendWhen == "" {
		sendWhen = "activity"
	}
	if since != "last_sent" && since != "last_digest" {
		if _, err := time.ParseDuration(since); err != nil {
			return digestSchedule{}, false, errors.New("digest since must be last_sent, last_digest, or a duration")
		}
	}
	switch sendWhen {
	case "problems", "activity", "always":
	default:
		return digestSchedule{}, false, errors.New("digest send_when must be problems, activity, or always")
	}
	tasks := true
	if rawTasks, exists := digest["tasks"]; exists && rawTasks != nil {
		enabled, ok := rawTasks.(bool)
		if !ok {
			return digestSchedule{}, false, errors.New("digest tasks must be true or false")
		}
		tasks = enabled
	}
	return digestSchedule{interval: interval, since: since, sendWhen: sendWhen, tasks: tasks}, true, nil
}

// digestRunEvents drops task-level events when a digest is runs-only.
func digestRunEvents(events []journal.DigestEvent, includeTasks bool) []journal.DigestEvent {
	if includeTasks {
		return events
	}
	kept := make([]journal.DigestEvent, 0, len(events))
	for _, event := range events {
		if event.TaskName == "" {
			kept = append(kept, event)
		}
	}
	return kept
}

// legacyDigestWarned remembers which profiles already logged the community
// skip warning for profile-level digests.
var legacyDigestWarned = struct {
	mu   sync.Mutex
	seen map[string]bool
}{seen: map[string]bool{}}

func warnLegacyDigestCommunity(profile *config.NotificationConfig) {
	name := "(unnamed)"
	if profile != nil && profile.ProfileName != "" {
		name = profile.ProfileName
	}
	legacyDigestWarned.mu.Lock()
	defer legacyDigestWarned.mu.Unlock()
	if legacyDigestWarned.seen[name] {
		return
	}
	legacyDigestWarned.seen[name] = true
	log.Warn("notifications", "skipping profile digest on community: digests require a Supporter license", "profile", name)
}

// legacyDigestSchedule reads the profile-level digest block that covers the
// legacy webhook and smtp channels. Named destinations use their own blocks.
func legacyDigestSchedule(profile *config.NotificationConfig) (digestSchedule, bool, error) {
	if profile == nil || len(profile.Digest) == 0 {
		return digestSchedule{}, false, nil
	}
	return configuredDigest(map[string]any{"digest": profile.Digest})
}

// digestEligibleEvent mirrors the supporter digest rule in the shared worker
// so legacy channels hold only non-critical, non-test events for digests.
func digestEligibleEvent(event journal.NotificationEvent) bool {
	if event.Severity == "critical" {
		return false
	}
	if test, _ := event.Payload["test"].(bool); test {
		return false
	}
	return true
}

func digestSince(schedule digestSchedule, state journal.DigestState, now time.Time) time.Time {
	switch schedule.since {
	case "last_sent":
		if !state.LastSentAt.IsZero() {
			return state.LastSentAt
		}
		if !state.LastDigestAt.IsZero() {
			return state.LastDigestAt
		}
	case "last_digest":
		if !state.LastDigestAt.IsZero() {
			return state.LastDigestAt
		}
	default:
		if duration, err := time.ParseDuration(schedule.since); err == nil {
			return now.Add(-duration)
		}
	}
	return now.Add(-schedule.interval)
}

type DigestPreview struct {
	Profile        string
	Channel        string
	Destination    string
	Interval       time.Duration
	Since          string
	SendWhen       string
	WindowStart    time.Time
	WindowEnd      time.Time
	EventCount     int
	ProblemCount   int
	WillSend       bool
	WillSendReason string
	Summary        string
}

func previewDigestDestination(ctx context.Context, store *journal.Store, profileName, channel, destination string, cfg map[string]any, now time.Time) (DigestPreview, bool, error) {
	var empty DigestPreview
	schedule, configured, err := configuredDigest(cfg)
	if err != nil {
		return empty, false, fmt.Errorf("notification destination %q: %w", destination, err)
	}
	if !configured {
		return empty, false, nil
	}
	providerType, _ := cfg["type"].(string)
	if channel != "" {
		providerType = channel
	}
	state, err := store.DigestState(ctx, providerType, destination)
	if err != nil {
		return empty, false, err
	}
	since := digestSince(schedule, state, now)
	events, err := store.DigestEvents(ctx, providerType, destination, since)
	if err != nil {
		return empty, false, err
	}
	events = digestRunEvents(events, schedule.tasks)
	problems := 0
	for _, event := range events {
		if event.Status == journal.StatusFailed || event.Severity == "error" || event.Severity == "critical" {
			problems++
		}
	}
	willSend := schedule.sendWhen == "always" || schedule.sendWhen == "activity" && len(events) > 0 || schedule.sendWhen == "problems" && problems > 0
	reason := ""
	switch {
	case schedule.sendWhen == "always":
		reason = "send_when is always"
	case len(events) == 0:
		reason = "no events in window"
	case schedule.sendWhen == "activity" && len(events) > 0:
		reason = "activity in window"
	case schedule.sendWhen == "problems" && problems > 0:
		reason = "problems in window"
	default:
		reason = "no problems in window"
	}
	summary, err := renderDigestSummary(cfg, events, since, now)
	if err != nil {
		return empty, false, fmt.Errorf("notification destination %q: %w", destination, err)
	}
	if profileName == "" {
		profileName = "(unnamed)"
	}
	return DigestPreview{
		Profile: profileName, Channel: providerType, Destination: destination,
		Interval: schedule.interval, Since: schedule.since, SendWhen: schedule.sendWhen,
		WindowStart: since, WindowEnd: now,
		EventCount: len(events), ProblemCount: problems,
		WillSend: willSend, WillSendReason: reason, Summary: summary,
	}, true, nil
}

func PreviewDigests(ctx context.Context, journalCfg journal.Config, profiles []*config.NotificationConfig, destination string) ([]DigestPreview, error) {
	store, err := journal.OpenConfig(journalCfg)
	if err != nil {
		return nil, err
	}
	defer store.Close()
	now := time.Now().UTC()
	var out []DigestPreview
	profileNameOf := func(profile *config.NotificationConfig) string {
		if profile != nil && profile.ProfileName != "" {
			return profile.ProfileName
		}
		return "(unnamed)"
	}
	for _, profile := range profiles {
		if profile == nil {
			continue
		}
		names := make([]string, 0, len(profile.Destinations))
		for name := range profile.Destinations {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if destination != "" && name != destination {
				continue
			}
			preview, ok, err := previewDigestDestination(ctx, store, profileNameOf(profile), "", name, profile.Destinations[name], now)
			if err != nil {
				return nil, err
			}
			if ok {
				out = append(out, preview)
			}
		}
		if license.Edition() == "community" {
			continue
		}
		_, configured, err := legacyDigestSchedule(profile)
		if err != nil {
			return nil, err
		}
		if !configured {
			continue
		}
		legacy := map[string]string{}
		if profile.SMTP != nil {
			legacy["smtp"] = "smtp"
		}
		if profile.Webhook != nil {
			legacy["webhook"] = "webhook"
		}
		legacyNames := make([]string, 0, len(legacy))
		for name := range legacy {
			legacyNames = append(legacyNames, name)
		}
		sort.Strings(legacyNames)
		for _, name := range legacyNames {
			if destination != "" && name != destination {
				continue
			}
			preview, ok, err := previewDigestDestination(ctx, store, profileNameOf(profile), legacy[name], name, map[string]any{"digest": profile.Digest}, now)
			if err != nil {
				return nil, err
			}
			if ok {
				out = append(out, preview)
			}
		}
	}
	return out, nil
}

func InitializeDigestDestinations(ctx context.Context, journalCfg journal.Config, profiles []*config.NotificationConfig) error {
	if len(profiles) == 0 {
		return nil
	}
	store, err := journal.OpenConfig(journalCfg)
	if err != nil {
		return err
	}
	defer store.Close()
	now := time.Now().UTC()
	for _, profile := range profiles {
		if profile == nil {
			continue
		}
		if len(profile.Digest) > 0 && license.Edition() == "community" {
			warnLegacyDigestCommunity(profile)
		}
		if len(profile.Digest) > 0 && license.Edition() != "community" {
			schedule, configured, err := legacyDigestSchedule(profile)
			if err != nil {
				return err
			}
			if configured {
				if profile.SMTP != nil {
					if err := store.EnsureDigestState(ctx, "smtp", "smtp", now.Add(schedule.interval)); err != nil {
						return err
					}
				}
				if profile.Webhook != nil {
					if err := store.EnsureDigestState(ctx, "webhook", "webhook", now.Add(schedule.interval)); err != nil {
						return err
					}
				}
			}
		}
		for name, cfg := range profile.Destinations {
			schedule, configured, err := configuredDigest(cfg)
			if err != nil {
				return err
			}
			if !configured {
				continue
			}
			providerType, _ := cfg["type"].(string)
			if err := store.EnsureDigestState(ctx, providerType, name, now.Add(schedule.interval)); err != nil {
				return err
			}
		}
	}
	return nil
}

func Run(ctx context.Context, journalCfg journal.Config, resolver ProfileResolver, interval time.Duration, destinationResolvers ...DestinationResolver) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	for {
		if _, err := Drain(ctx, journalCfg, resolver, 100, destinationResolvers...); err != nil && ctx.Err() == nil {
			log.Warn("notifications", "delivery worker pass failed", "error", err.Error())
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return
		case <-timer.C:
		}
	}
}
