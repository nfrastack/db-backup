// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
// SPDX-License-Identifier: LicenseRef-NSLv1
//
// This file is part of the Supported (Supporter) edition of db-backup and is
// licensed under the Nfrastack Supporter License v1 (NSLv1).
// It is excluded from the Community build. !community.

//go:build !community

package notification

import (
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

type zulipConfig struct {
	Site        string            `yaml:"site"`
	BotEmail    string            `yaml:"bot_email"`
	APIKey      string            `yaml:"api_key"`
	MessageType string            `yaml:"message_type"`
	Stream      string            `yaml:"stream"`
	Topic       string            `yaml:"topic"`
	Recipients  []string          `yaml:"recipients"`
	TLS         *config.TLSConfig `yaml:"tls"`
	Timeout     string            `yaml:"timeout"`
}

type zulipProvider struct{}

func (zulipProvider) Send(ctx context.Context, cfg map[string]any, item journal.Notification) error {
	var decoded zulipConfig
	if err := decodeDestination(cfg, &decoded); err != nil {
		return err
	}
	site, err := config.ResolveSecret(decoded.Site)
	if err != nil {
		return fmt.Errorf("resolve Zulip site: %w", err)
	}
	parsed, err := url.Parse(site)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" {
		return errors.New("Zulip site must be an HTTPS base URL without user info or query parameters")
	}
	botEmail, err := config.ResolveSecret(decoded.BotEmail)
	if err != nil {
		return fmt.Errorf("resolve Zulip bot email: %w", err)
	}
	apiKey, err := config.ResolveSecret(decoded.APIKey)
	if err != nil {
		return fmt.Errorf("resolve Zulip API key: %w", err)
	}
	if botEmail == "" || apiKey == "" {
		return errors.New("Zulip bot_email and api_key are required")
	}
	messageType := strings.ToLower(strings.TrimSpace(decoded.MessageType))
	if messageType == "" {
		messageType = "stream"
	}
	text, err := destinationText(cfg, item)
	if err != nil {
		return err
	}
	values := url.Values{}
	values.Set("type", messageType)
	values.Set("content", text)
	switch messageType {
	case "stream":
		if decoded.Stream == "" || decoded.Topic == "" {
			return errors.New("Zulip stream notifications require stream and topic")
		}
		values.Set("to", decoded.Stream)
		values.Set("topic", decoded.Topic)
	case "private":
		if len(decoded.Recipients) == 0 {
			return errors.New("Zulip private notifications require recipients")
		}
		recipients, err := json.Marshal(decoded.Recipients)
		if err != nil {
			return fmt.Errorf("encode Zulip recipients: %w", err)
		}
		values.Set("to", string(recipients))
	default:
		return errors.New("Zulip message_type must be stream or private")
	}
	client, err := newHTTPClient(&httpDestinationConfig{TLS: decoded.TLS, Timeout: decoded.Timeout})
	if err != nil {
		return err
	}
	endpoint := strings.TrimRight(parsed.String(), "/") + "/api/v1/messages"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(values.Encode()))
	if err != nil {
		return err
	}
	req.SetBasicAuth(botEmail, apiKey)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "db-backup-notification/1")
	return performHTTPRequest(ctx, client, req)
}
