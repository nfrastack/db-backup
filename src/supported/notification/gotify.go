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

type gotifyConfig struct {
	URL      string            `yaml:"url"`
	Token    string            `yaml:"token"`
	Title    string            `yaml:"title"`
	Priority int               `yaml:"priority"`
	TLS      *config.TLSConfig `yaml:"tls"`
	Timeout  string            `yaml:"timeout"`
}

type gotifyProvider struct{}

func (gotifyProvider) Send(ctx context.Context, cfg map[string]any, item journal.Notification) error {
	var decoded gotifyConfig
	if err := decodeDestination(cfg, &decoded); err != nil {
		return err
	}
	baseURL, err := config.ResolveSecret(decoded.URL)
	if err != nil {
		return fmt.Errorf("resolve Gotify URL: %w", err)
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" {
		return errors.New("Gotify URL must be an HTTPS base URL without user info or query parameters")
	}
	token, err := config.ResolveSecret(decoded.Token)
	if err != nil {
		return fmt.Errorf("resolve Gotify token: %w", err)
	}
	if token == "" {
		return errors.New("Gotify token is required")
	}
	title := decoded.Title
	if title == "" {
		title = "db-backup: " + item.JobName + " " + item.Status
	}
	text, err := destinationText(cfg, item)
	if err != nil {
		return err
	}
	payload := struct {
		Message  string `json:"message"`
		Title    string `json:"title"`
		Priority int    `json:"priority"`
	}{
		Message: text, Title: title, Priority: decoded.Priority,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode Gotify message: %w", err)
	}
	endpoint := strings.TrimRight(parsed.String(), "/") + "/message"
	query := url.Values{}
	query.Set("token", token)
	client, err := newHTTPClient(&httpDestinationConfig{TLS: decoded.TLS, Timeout: decoded.Timeout})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"?"+query.Encode(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "db-backup-notification/1")
	return performHTTPRequest(ctx, client, req)
}
