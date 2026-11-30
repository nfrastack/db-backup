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
	"strconv"
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/database/common"
	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/log"
)

func Allows(profile *config.NotificationConfig, eventType string) bool {
	if profile == nil {
		return false
	}
	if len(profile.Events) == 0 {
		switch eventType {
		case journal.EventRunStarted, journal.EventRunSucceeded, journal.EventRunFailed:
			return true
		default:
			return false
		}
	}
	for _, allowed := range profile.Events {
		if allowed == eventType {
			return true
		}
	}
	return false
}

func EmitRun(ctx context.Context, journalCfg journal.Config, job config.JobConfig, runID, eventType, status, category, message string) error {
	if job.NotificationCfg == nil {
		return nil
	}
	severity := "info"
	payload := map[string]any{}
	if eventType == journal.EventRunFailed {
		severity = "error"
		if category != "" {
			payload["category"] = category
		}
		if message != "" {
			payload["message"] = strings.ReplaceAll(strings.TrimSpace(message), "\n", " ")
		}
	}
	return Emit(ctx, journalCfg, job.NotificationCfg, journal.NotificationEvent{
		Key: runID + ":" + strings.TrimPrefix(eventType, "run."), RunID: runID, Type: eventType, Severity: severity,
		JobName: job.Name, Engine: job.Type, Status: status, Payload: payload, OccurredAt: time.Now().UTC(),
	})
}

func Emit(ctx context.Context, journalCfg journal.Config, profile *config.NotificationConfig, event journal.NotificationEvent) error {
	return emit(ctx, journalCfg, profile, event, false)
}

func Test(ctx context.Context, journalCfg journal.Config, profile *config.NotificationConfig) error {
	if profile == nil || (profile.Webhook == nil && profile.SMTP == nil && len(profile.Destinations) == 0) {
		return errors.New("notification test requires at least one destination")
	}
	return emit(ctx, journalCfg, profile, testNotificationEvent(), true)
}

func TestDestination(ctx context.Context, journalCfg journal.Config, profile *config.NotificationConfig, name string) error {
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
	return emit(ctx, journalCfg, &clone, testNotificationEvent(), true)
}

func testNotificationEvent() journal.NotificationEvent {
	key := "notification-test:" + strconv.FormatInt(time.Now().UnixNano(), 10)
	return journal.NotificationEvent{
		Key: key, Type: journal.EventRunSucceeded, Severity: "info", JobName: "notification-test",
		Status: journal.StatusSucceeded, Payload: map[string]any{"test": true}, OccurredAt: time.Now().UTC(),
	}
}

func emit(ctx context.Context, journalCfg journal.Config, profile *config.NotificationConfig, event journal.NotificationEvent, force bool) error {
	profileDisabled := profile != nil && profile.Enabled != nil && !*profile.Enabled
	eventSuppressed := profileDisabled || !force && !Allows(profile, event.Type)
	if profileDisabled {
		log.Trace("notifications", "profile disabled", "event_key", event.Key, "event_type", event.Type)
	} else if eventSuppressed {
		log.Trace("notifications", "event filtered", "event_key", event.Key, "event_type", event.Type)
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
	if len(profile.Destinations) > 0 {
		if SupporterDestinations == nil {
			return errors.New("notification destinations require Supporter")
		}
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
	if store == nil {
		store, err = journal.OpenConfig(journalCfg)
		if err != nil {
			return err
		}
	}
	defer store.Close()
	if err := store.EnqueueNotification(ctx, event, destinations); err != nil {
		log.Warn("notifications", "event enqueue failed", "event_key", event.Key, "error", err.Error())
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
	log.Debug("notifications", "event enqueued", "event_key", event.Key, "event_type", event.Type, "destinations", len(destinations))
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
				deliveryErr = deliverWebhook(ctx, store, profile, item)
			case "smtp":
				deliveryErr = deliverSMTP(ctx, store, profile, item)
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
		log.Warn("notifications", "delivery claim failed", "event_key", item.EventKey, "channel", channel, "error", err.Error())
		return err
	}
	started := time.Now()
	log.Debug("notifications", "delivery started", "event_key", item.EventKey, "channel", channel, "attempt", attempt)
	sendErr := send()
	if sendErr == nil {
		if err := store.FinishNotificationAttempt(ctx, item.ID, attempt, "sent", "", time.Since(started), time.Time{}); err != nil {
			log.Warn("notifications", "delivery result persistence failed", "event_key", item.EventKey, "channel", channel, "error", err.Error())
			return err
		}
		log.Debug("notifications", "delivery sent", "event_key", item.EventKey, "channel", channel, "attempt", attempt)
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
		log.Warn("notifications", "delivery failure persistence failed", "event_key", item.EventKey, "channel", channel, "error", finishErr.Error())
		return errors.Join(sendErr, finishErr)
	}
	log.Warn("notifications", "delivery failed", "event_key", item.EventKey, "channel", channel, "attempt", attempt, "status", status, "error", message)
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

func sendWebhookWithClient(ctx context.Context, cfg *config.WebhookConfig, item journal.Notification, client *http.Client) error {
	if cfg == nil || cfg.URL == "" {
		return errors.New("webhook url is required")
	}
	parsed, err := url.Parse(cfg.URL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return errors.New("webhook url must use https")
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
		Payload:       json.RawMessage(item.PayloadJSON),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal webhook payload: %w", err)
	}
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	signature := signWebhook(secret, timestamp, item.EventKey, body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "db-backup-notification/1")
	req.Header.Set("X-DBB-Event-Id", item.EventKey)
	req.Header.Set("X-DBB-Timestamp", timestamp)
	req.Header.Set("X-DBB-Signature", signature)
	resp, err := client.Do(req)
	if err != nil {
		if urlErr, ok := err.(*url.Error); ok {
			return errors.New(urlErr.Err.Error())
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("webhook returned %s", resp.Status)
	}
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
