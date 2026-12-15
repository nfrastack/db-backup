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
	core "github.com/nfrastack/db-backup/internal/notification"
	"github.com/nfrastack/db-backup/internal/license"
	"github.com/nfrastack/db-backup/internal/journal"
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
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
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
	data := notificationTemplateData(item)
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
	req.Header.Set("User-Agent", "db-backup-notification/1")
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

func notificationTemplateData(item journal.Notification) map[string]any {
	payload := map[string]any{}
	if json.Unmarshal([]byte(item.PayloadJSON), &payload) != nil {
		payload = map[string]any{}
	}
	community := license.Edition() == "community"
	isDigest := item.Type == journal.EventDigestReady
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
	}
	isTest, _ := payload["test"].(bool)
	job := item.JobName
	if !community && item.Engine != "" {
		job += " (" + item.Engine + ")"
	}
	if !isDigest {
		text += "\nJob: " + job
		text += "\nEvent: " + item.Type
	}
	if !community {
		if item.RunID != "" {
			text += "\nRun: " + item.RunID
		}
		if item.TaskName != "" {
			text += "\nTask: " + item.TaskName
		}
	}
	if !item.OccurredAt.IsZero() {
		text += "\nTime: " + item.OccurredAt.Local().Format("2006-01-02 15:04:05 MST")
	}
	if isTest && !isDigest {
		if name, ok := payload["profile"].(string); ok && name != "" {
			channel := item.Channel
			if channel != "" {
				text += "\nProfile: " + name + " (" + channel + ")"
			} else {
				text += "\nProfile: " + name
			}
		}
	}
	if host, ok := payload["host"].(string); ok && host != "" {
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
			text += "\n\n" + message
		}
	}
	if isTest {
		if item.Channel != "" {
			text += "\n\nThis is a test delivery of the " + item.Channel + " notification backend."
		} else {
			text += "\n\nThis is a test delivery - no backup was run."
		}
	}
	if trailer := core.TrailerText(isTest); trailer != "" {
		text += "\n\n" + trailer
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
