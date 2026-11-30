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
	"time"

	"github.com/nfrastack/db-backup/internal/config"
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

func notificationTemplateData(item journal.Notification) map[string]any {
	payload := map[string]any{}
	if json.Unmarshal([]byte(item.PayloadJSON), &payload) != nil {
		payload = map[string]any{}
	}
	text := "db-backup: " + item.JobName + " " + item.Status
	if item.RunID != "" {
		text += "\nRun: " + item.RunID
	}
	if !item.OccurredAt.IsZero() {
		text += "\nTime: " + item.OccurredAt.Format(time.RFC3339)
	}
	if item.TaskName != "" {
		text += "\nTask: " + item.TaskName
	}
	if message, ok := payload["message"].(string); ok && message != "" {
		text += "\nError: " + message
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
