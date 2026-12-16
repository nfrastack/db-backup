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

type mattermostConfig struct {
	URL      string            `yaml:"url"`
	Username string            `yaml:"username"`
	Channel  string            `yaml:"channel"`
	IconURL  string            `yaml:"icon_url"`
	TLS      *config.TLSConfig `yaml:"tls"`
	Timeout  string            `yaml:"timeout"`
}

type mattermostProvider struct{}

func (mattermostProvider) Send(ctx context.Context, cfg map[string]any, item journal.Notification) error {
	var decoded mattermostConfig
	if err := decodeDestination(cfg, &decoded); err != nil {
		return err
	}
	webhookURL, err := config.ResolveSecret(decoded.URL)
	if err != nil {
		return fmt.Errorf("resolve Mattermost webhook URL: %w", err)
	}
	parsed, err := url.Parse(webhookURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil {
		return errors.New("Mattermost webhook URL must be HTTPS without user info")
	}
	text, err := destinationText(cfg, item)
	if err != nil {
		return err
	}
	payload := struct {
		Text     string `json:"text"`
		Username string `json:"username,omitempty"`
		Channel  string `json:"channel,omitempty"`
		IconURL  string `json:"icon_url,omitempty"`
	}{
		Text: text, Username: decoded.Username,
		Channel: decoded.Channel, IconURL: decoded.IconURL,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode Mattermost message: %w", err)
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
