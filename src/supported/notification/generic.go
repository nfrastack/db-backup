// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
// SPDX-License-Identifier: LicenseRef-NSLv1
//
// This file is part of the Supported (Supporter) edition of db-backup and is
// licensed under the Nfrastack Supporter License v1 (NSLv1).
// It is excluded from the Community build. !community.

//go:build !community

package notification

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"text/template"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/license"
	core "github.com/nfrastack/db-backup/internal/notification"
)

type genericHTTPProvider struct{}

func (genericHTTPProvider) Send(ctx context.Context, cfg map[string]any, item journal.Notification) error {
	decoded, err := decodeHTTPConfig(cfg)
	if err != nil {
		return err
	}
	rawURL, err := config.ResolveSecret(decoded.URL)
	if err != nil {
		return fmt.Errorf("resolve notification url: %w", err)
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil {
		return errors.New("notification url must be an HTTPS URL without user info")
	}
	method := strings.ToUpper(strings.TrimSpace(decoded.Method))
	if method == "" {
		method = http.MethodPost
	}
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
	default:
		return errors.New("notification method must be POST, PUT, or PATCH")
	}
	if strings.TrimSpace(decoded.Body) == "" {
		return errors.New("notification body template is required")
	}
	bodyTemplate, err := template.New("notification").Option("missingkey=error").Funcs(template.FuncMap{
		"json": func(value any) (string, error) {
			data, err := json.Marshal(value)
			return string(data), err
		},
	}).Parse(decoded.Body)
	if err != nil {
		return fmt.Errorf("parse notification body template: %w", err)
	}
	var body bytes.Buffer
	data := notificationTemplateData(cfg, item)
	text, err := destinationText(cfg, item)
	if err != nil {
		return err
	}
	data["Text"] = text
	if err := bodyTemplate.Execute(&body, data); err != nil {
		return fmt.Errorf("render notification body template: %w", err)
	}
	client, err := newHTTPClient(decoded)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, bytes.NewReader(body.Bytes()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	for name, value := range decoded.Headers {
		if !validNotificationHeader(name) {
			return fmt.Errorf("invalid notification header %q", name)
		}
		resolved, err := config.ResolveSecret(value)
		if err != nil {
			return fmt.Errorf("resolve notification header %q: %w", name, err)
		}
		req.Header.Set(name, resolved)
	}
	return performHTTPRequest(ctx, client, req)
}

func pluralWord(count int, word string) string {
	if count == 1 {
		return word
	}
	return word + "s"
}

func toInt(value any) int {
	switch v := value.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}

func communityText(item journal.Notification, payload map[string]any, fields map[string]bool, community, isDigest, isTest, markdown bool) string {
	show := func(key string) bool { return core.FieldShown(fields, key) }
	text := "db-backup: " + item.JobName + " " + item.Status
	if isDigest {
		count := toInt(payload["count"])
		problems := toInt(payload["problems"])
		if count == 0 {
			text = "Digest: no new events"
		} else if problems > 0 {
			text = fmt.Sprintf("Digest: %d events, %d failed", int(count), int(problems))
		} else {
			text = fmt.Sprintf("Digest: %d events, all succeeded", int(count))
		}
		if count > 0 {
			jobs, runs := toInt(payload["jobs"]), toInt(payload["runs"])
			text += fmt.Sprintf("\nCollected from %d %s in %d %s", jobs, pluralWord(jobs, "job"), runs, pluralWord(runs, "run"))
		}
		if hosts := payloadString(payload, "hosts"); hosts != "" && show("host") {
			text += "\nHost: " + hosts
		}
		if window := core.FormatWindow(payloadString(payload, "since"), payloadString(payload, "until")); window != "" && show("window") {
			text += "\nWindow: " + window
		}
	}
	job := item.JobName
	if !community && item.Engine != "" {
		job += " (" + item.Engine + ")"
	}
	if !isDigest {
		text += "\nJob: " + job
		text += "\nEvent: " + item.Type
	}
	if !community {
		if show("run") && item.RunID != "" {
			text += "\nRun: " + item.RunID
		}
		if show("task") && item.TaskName != "" {
			text += "\nTask: " + item.TaskName
		}
	}
	if show("time") && !item.OccurredAt.IsZero() {
		text += "\nTime: " + item.OccurredAt.Local().Format("2006-01-02 15:04:05 MST")
	}
	if isTest && !isDigest {
		if name, ok := payload["profile"].(string); ok && name != "" && show("profile") {
			channel := item.Channel
			if channel != "" {
				text += "\nProfile: " + name + " (" + channel + ")"
			} else {
				text += "\nProfile: " + name
			}
		}
	}
	if host, ok := payload["host"].(string); ok && host != "" && show("host") {
		text += "\nHost: " + host
	}
	if !community {
		if message, ok := payload["message"].(string); ok && message != "" {
			if isDigest {
				text += "\n\n" + message
			} else {
				text += "\n\nError: " + message
			}
		} else if category, ok := payload["category"].(string); ok && category != "" {
			text += "\nCategory: " + category
		}
	} else if isDigest {
		if message, ok := payload["message"].(string); ok && message != "" {
			if custom, _ := payload["custom_summary"].(bool); custom {
				text += "\n\n" + message
			} else if markdown {
				text += "\n\n" + core.MarkdownDigestSummary(message)
			} else {
				text += "\n\n" + core.PrefixDigestStatus(message)
			}
		}
	}
	if isTest {
		if item.Channel != "" {
			text += "\n\nThis is a test delivery of the " + item.Channel + " notification backend."
		} else {
			text += "\n\nThis is a test of the notification backend. No other operations were performed."
		}
	}
	return text
}

func payloadString(payload map[string]any, key string) string {
	s, _ := payload[key].(string)
	return s
}

func supporterText(item journal.Notification, payload map[string]any, fields map[string]bool, isDigest, isRun, isTest, markdown bool) string {
	show := func(key string) bool { return core.FieldShown(fields, key) }
	str := func(key string) string {
		value, _ := payload[key].(string)
		return value
	}
	timed := func(prefix, format string) string {
		if item.OccurredAt.IsZero() {
			return ""
		}
		return prefix + item.OccurredAt.Local().Format(format)
	}
	var text strings.Builder
	if isDigest {
		count := toInt(payload["count"])
		problems := toInt(payload["problems"])
		if count == 0 {
			text.WriteString("Backup digest: no new events")
		} else if problems > 0 {
			problemWord := "problems"
			if problems == 1 {
				problemWord = "problem"
			}
			fmt.Fprintf(&text, "Backup digest: %d %s across %d events", problems, problemWord, count)
		} else {
			fmt.Fprintf(&text, "Backup digest: %d events, all succeeded", count)
		}
		if count > 0 {
			jobs, runs := toInt(payload["jobs"]), toInt(payload["runs"])
			fmt.Fprintf(&text, "\nCollected from %d %s in %d %s", jobs, pluralWord(jobs, "job"), runs, pluralWord(runs, "run"))
		}
		if hosts := payloadString(payload, "hosts"); hosts != "" && show("host") {
			fmt.Fprintf(&text, "\nHost: %s", hosts)
		}
		if window := core.FormatWindow(payloadString(payload, "since"), payloadString(payload, "until")); window != "" && show("window") {
			fmt.Fprintf(&text, "\nWindow: %s", window)
		}
		if message := str("message"); message != "" && show("summary") {
			if custom, _ := payload["custom_summary"].(bool); custom {
				text.WriteString("\n\n" + message)
			} else if markdown {
				text.WriteString("\n\n" + core.MarkdownDigestSummary(message))
			} else {
				text.WriteString("\n\n" + core.PrefixDigestStatus(message))
			}
		}
		if showDuration, showSize := show("duration"), show("size"); showDuration || showSize {
			if usage := core.FormatDigestUsage(core.ParseDigestJobStats(payload), showDuration, showSize); usage != "" {
				text.WriteString("\n\nTime spent / final size:\n" + usage)
			}
		}
		if show("time") {
			text.WriteString(timed("\nSent: ", "2006-01-02 15:04:05 MST"))
		}
		return text.String()
	}
	if isTest {
		fmt.Fprintf(&text, "db-backup: %s %s", item.JobName, item.Status)
		channel := item.Channel
		if channel == "" {
			channel = "smtp"
		}
		fmt.Fprintf(&text, "\nNotification test via %s", channel)
		if profile := str("profile"); profile != "" && show("profile") {
			fmt.Fprintf(&text, "\n\nProfile: %s", profile)
		}
		if host := str("host"); host != "" && show("host") {
			fmt.Fprintf(&text, "\nHost: %s", host)
		}
		if show("time") {
			text.WriteString(timed("\nTime: ", "2006-01-02 15:04:05 MST"))
		}
		text.WriteString("\n\nThis is a test of the notification backend. No other operations were performed.")
		return text.String()
	}
	if isRun {
		fmt.Fprintf(&text, "db-backup: %s %s", item.JobName, item.Status)
		if show("job") {
			fmt.Fprintf(&text, "\nJob: %s", item.JobName)
		}
		if show("engine") && item.Engine != "" {
			fmt.Fprintf(&text, "\nEngine: %s", item.Engine)
		}
		if show("error") && item.Type == journal.EventRunFailed {
			if message := str("message"); message != "" {
				fmt.Fprintf(&text, "\n\nError: %s", message)
			} else if category := str("category"); category != "" {
				fmt.Fprintf(&text, "\n\nError category: %s", category)
			}
			if task := str("failed_task"); show("failed_task") && task != "" {
				fmt.Fprintf(&text, "\nFailed task: %s", task)
				if n := toInt(payload["failed_tasks"]); n > 1 {
					fmt.Fprintf(&text, " (+%d more failed tasks)", n-1)
				}
			}
		}
		if show("duration") {
			if duration := str("duration"); duration != "" {
				fmt.Fprintf(&text, "\nDuration: %s", duration)
			}
		}
		if show("size") {
			if size := core.PayloadSize(payload); size > 0 {
				fmt.Fprintf(&text, "\nSize: %s", core.FormatBytes(size))
			}
		}
		if show("run") && item.RunID != "" {
			fmt.Fprintf(&text, "\nRun: %s", item.RunID)
		}
		if show("host") {
			if host := str("host"); host != "" {
				fmt.Fprintf(&text, "\nHost: %s", host)
			}
		}
		if show("time") {
			text.WriteString(timed("\nTime: ", "2006-01-02 15:04:05 MST"))
		}
		return text.String()
	}
	fmt.Fprintf(&text, "Job: %s\nEvent: %s", item.JobName, item.Type)
	if show("run") && item.RunID != "" {
		fmt.Fprintf(&text, "\nRun: %s", item.RunID)
	}
	if show("task") && item.TaskName != "" {
		fmt.Fprintf(&text, "\nTask: %s", item.TaskName)
	}
	if show("time") {
		text.WriteString(timed("\nTime: ", "2006-01-02 15:04:05 MST"))
	}
	if show("host") {
		if host := str("host"); host != "" {
			fmt.Fprintf(&text, "\nHost: %s", host)
		}
	}
	if show("error") {
		if message := str("message"); message != "" {
			fmt.Fprintf(&text, "\nError: %s", message)
		} else if category := str("category"); category != "" {
			fmt.Fprintf(&text, "\nError category: %s", category)
		}
	}
	return text.String()
}

func notificationTemplateData(cfg map[string]any, item journal.Notification) map[string]any {
	payload := map[string]any{}
	if json.Unmarshal([]byte(item.PayloadJSON), &payload) != nil {
		payload = map[string]any{}
	}
	community := license.Edition() == "community"
	isDigest := item.Type == journal.EventDigestReady
	isTest, _ := payload["test"].(bool)
	isRun := item.Type == journal.EventRunSucceeded || item.Type == journal.EventRunFailed
	fields := core.DestinationFields(cfg)
	if community {
		fields = nil
	}
	provider, _ := cfg["type"].(string)
	markdown := core.MarkdownProvider(provider, cfg)
	var text string
	if !community && (isDigest || isRun || isTest) {
		text = supporterText(item, payload, fields, isDigest, isRun, isTest, markdown)
	} else {
		text = communityText(item, payload, fields, community, isDigest, isTest, markdown)
	}
	if trailer := core.TrailerText(isTest); trailer != "" {
		text += "\n\n" + trailer
	}
	if custom, _ := cfg["footer"].(string); strings.TrimSpace(custom) != "" {
		custom = core.ExpandPlaceholders(strings.TrimSpace(custom), item.Channel, core.PlaceholderDataFor(item, payload))
		text += "\n\n" + custom
	}
	if !strings.EqualFold(strings.TrimSpace(provider), "smtp") {
		showTag, _ := cfg["delivery_tag"].(bool)
		if showTag || isTest {
			text += "\n\n" + core.DeliveryTag(item, core.EffectiveFormat(provider, cfg), "")
		}
	}
	return map[string]any{
		"EventID": item.EventKey, "Type": item.Type, "OccurredAt": item.OccurredAt,
		"Severity": item.Severity, "RunID": item.RunID, "JobName": item.JobName,
		"Engine": item.Engine, "Status": item.Status, "TaskID": item.TaskID,
		"TaskSeq": item.TaskSeq, "TaskKind": item.TaskKind, "TaskName": item.TaskName,
		"Payload": payload, "Text": text,
	}
}

func validNotificationHeader(name string) bool {
	if name == "" {
		return false
	}
	for _, blocked := range []string{"Host", "Content-Length", "Transfer-Encoding", "Connection"} {
		if strings.EqualFold(name, blocked) {
			return false
		}
	}
	for _, char := range name {
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' {
			continue
		}
		if !strings.ContainsRune("!#$%&'*+-.^_`|~", char) {
			return false
		}
	}
	return true
}
