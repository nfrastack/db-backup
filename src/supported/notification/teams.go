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

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
)

type teamsConfig struct {
	URL     string            `yaml:"url"`
	Title   string            `yaml:"title"`
	TLS     *config.TLSConfig `yaml:"tls"`
	Timeout string            `yaml:"timeout"`
}

type teamsProvider struct{}

func (teamsProvider) Send(ctx context.Context, cfg map[string]any, item journal.Notification) error {
	var decoded teamsConfig
	if err := decodeDestination(cfg, &decoded); err != nil {
		return err
	}
	webhookURL, err := config.ResolveSecret(decoded.URL)
	if err != nil {
		return fmt.Errorf("resolve Teams webhook URL: %w", err)
	}
	parsed, err := url.Parse(webhookURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
		return errors.New("Teams webhook URL must be HTTPS without user info")
	}
	title := decoded.Title
	if title == "" {
		title = "db-backup: " + item.JobName + " " + item.Status
	}
	text, err := destinationText(cfg, item)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"type": "message",
		"attachments": []any{map[string]any{
			"contentType": "application/vnd.microsoft.card.adaptive",
			"contentUrl":  nil,
			"content": map[string]any{
				"$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
				"type":    "AdaptiveCard",
				"version": "1.4",
				"body": []any{map[string]any{
					"type": "TextBlock", "text": title + "\n\n" + text, "wrap": true,
				}},
			},
		}},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode Teams message: %w", err)
	}
	client, err := newHTTPClient(&httpDestinationConfig{TLS: decoded.TLS, Timeout: decoded.Timeout})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "db-backup-notification/1")
	return performHTTPRequest(ctx, client, req)
}
