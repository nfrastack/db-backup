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

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
)

type telegramConfig struct {
	Token               string            `yaml:"token"`
	ChatID              string            `yaml:"chat_id"`
	APIURL              string            `yaml:"api_url"`
	ParseMode           string            `yaml:"parse_mode"`
	DisableNotification bool              `yaml:"disable_notification"`
	TLS                 *config.TLSConfig `yaml:"tls"`
	Timeout             string            `yaml:"timeout"`
}

type telegramProvider struct{}

func (telegramProvider) Send(ctx context.Context, cfg map[string]any, item journal.Notification) error {
	var decoded telegramConfig
	if err := decodeDestination(cfg, &decoded); err != nil {
		return err
	}
	token, err := config.ResolveSecret(decoded.Token)
	if err != nil {
		return fmt.Errorf("resolve Telegram token: %w", err)
	}
	if token == "" || strings.TrimSpace(decoded.ChatID) == "" {
		return errors.New("Telegram token and chat_id are required")
	}
	apiURL := decoded.APIURL
	if apiURL == "" {
		apiURL = "https://api.telegram.org"
	}
	apiURL, err = config.ResolveSecret(apiURL)
	if err != nil {
		return fmt.Errorf("resolve Telegram API URL: %w", err)
	}
	parsed, err := url.Parse(apiURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" {
		return errors.New("Telegram API URL must be an HTTPS base URL without user info or query parameters")
	}
	text, err := destinationText(cfg, item)
	if err != nil {
		return err
	}
	payload := struct {
		ChatID              string `json:"chat_id"`
		Text                string `json:"text"`
		ParseMode           string `json:"parse_mode,omitempty"`
		DisableNotification bool   `json:"disable_notification"`
		LinkPreviewOptions  struct {
			IsDisabled bool `json:"is_disabled"`
		} `json:"link_preview_options"`
	}{
		ChatID: decoded.ChatID, Text: truncateNotificationText(text, 4096),
		ParseMode: decoded.ParseMode, DisableNotification: decoded.DisableNotification,
	}
	payload.LinkPreviewOptions.IsDisabled = true
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode Telegram message: %w", err)
	}
	client, err := newHTTPClient(&httpDestinationConfig{TLS: decoded.TLS, Timeout: decoded.Timeout})
	if err != nil {
		return err
	}
	endpoint := strings.TrimRight(parsed.String(), "/") + "/bot" + url.PathEscape(token) + "/sendMessage"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "db-backup-notification/1")
	return performHTTPRequest(ctx, client, req)
}
