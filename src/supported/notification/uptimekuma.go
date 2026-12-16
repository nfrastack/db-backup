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
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
)

type uptimeKumaConfig struct {
	URL       string            `yaml:"url"`
	PushToken string            `yaml:"push_token"`
	Message   string            `yaml:"message"`
	Ping      string            `yaml:"ping"`
	TLS       *config.TLSConfig `yaml:"tls"`
	Timeout   string            `yaml:"timeout"`
}

type uptimeKumaProvider struct{}

func (uptimeKumaProvider) Send(ctx context.Context, cfg map[string]any, item journal.Notification) error {
	if item.Status != journal.StatusSucceeded && item.Status != journal.StatusFailed {
		return nil
	}
	var decoded uptimeKumaConfig
	if err := decodeDestination(cfg, &decoded); err != nil {
		return err
	}
	baseURL, err := config.ResolveSecret(decoded.URL)
	if err != nil {
		return fmt.Errorf("resolve Uptime Kuma URL: %w", err)
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" {
		return errors.New("Uptime Kuma URL must be an HTTPS base URL without user info or query parameters")
	}
	pushToken, err := config.ResolveSecret(decoded.PushToken)
	if err != nil {
		return fmt.Errorf("resolve Uptime Kuma push token: %w", err)
	}
	if pushToken == "" {
		return errors.New("Uptime Kuma push_token is required")
	}
	status := "down"
	if item.Status == journal.StatusSucceeded {
		status = "up"
	}
	message := decoded.Message
	if _, customized := cfg["template"]; customized {
		message, err = destinationText(cfg, item)
		if err != nil {
			return err
		}
	} else if message == "" {
		message = item.JobName + " " + item.Status
	}
	endpoint := strings.TrimRight(parsed.String(), "/") + "/api/push/" + url.PathEscape(pushToken)
	query := url.Values{}
	query.Set("status", status)
	query.Set("msg", message)
	if decoded.Ping != "" {
		query.Set("ping", decoded.Ping)
	}
	client, err := newHTTPClient(&httpDestinationConfig{TLS: decoded.TLS, Timeout: decoded.Timeout})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "db-backup-notification/1")
	return performHTTPRequest(ctx, client, req)
}
