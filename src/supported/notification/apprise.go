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

type appriseConfig struct {
	URL              string            `yaml:"url"`
	Key              string            `yaml:"key"`
	Title            string            `yaml:"title"`
	NotificationType string            `yaml:"notification_type"`
	TLS              *config.TLSConfig `yaml:"tls"`
	Timeout          string            `yaml:"timeout"`
}

type appriseProvider struct{}

func (appriseProvider) Send(ctx context.Context, cfg map[string]any, item journal.Notification) error {
	var decoded appriseConfig
	if err := decodeDestination(cfg, &decoded); err != nil {
		return err
	}
	baseURL, err := config.ResolveSecret(decoded.URL)
	if err != nil {
		return fmt.Errorf("resolve Apprise API URL: %w", err)
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" {
		return errors.New("Apprise API URL must be an HTTPS base URL without user info or query parameters")
	}
	notificationType := strings.ToLower(strings.TrimSpace(decoded.NotificationType))
	if notificationType == "" {
		switch item.Status {
		case journal.StatusSucceeded:
			notificationType = "success"
		case journal.StatusFailed:
			notificationType = "failure"
		default:
			notificationType = "info"
		}
	}
	switch notificationType {
	case "info", "success", "warning", "failure":
	default:
		return errors.New("Apprise notification_type must be info, success, warning, or failure")
	}
	title := decoded.Title
	if title == "" {
		title = "db-backup: " + item.JobName + " " + item.Status
	}
	endpoint := strings.TrimRight(parsed.String(), "/") + "/notify"
	if decoded.Key != "" {
		key, err := config.ResolveSecret(decoded.Key)
		if err != nil {
			return fmt.Errorf("resolve Apprise API key: %w", err)
		}
		if key != "" {
			endpoint += "/" + url.PathEscape(key)
		}
	}
	text, err := destinationText(cfg, item)
	if err != nil {
		return err
	}
	values := url.Values{}
	values.Set("body", text)
	values.Set("title", title)
	values.Set("type", notificationType)
	client, err := newHTTPClient(&httpDestinationConfig{TLS: decoded.TLS, Timeout: decoded.Timeout})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(values.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "db-backup-notification/1")
	return performHTTPRequest(ctx, client, req)
}
