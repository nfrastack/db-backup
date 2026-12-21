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
	"strconv"
	"strings"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
	core "github.com/nfrastack/db-backup/internal/notification"
)

type ntfyConfig struct {
	URL      string            `yaml:"url"`
	Topic    string            `yaml:"topic"`
	Token    string            `yaml:"token"`
	Title    string            `yaml:"title"`
	Format   string            `yaml:"format"`
	Priority int               `yaml:"priority"`
	Tags     []string          `yaml:"tags"`
	Click    string            `yaml:"click"`
	TLS      *config.TLSConfig `yaml:"tls"`
	Timeout  string            `yaml:"timeout"`
}

type ntfyProvider struct{}

func (ntfyProvider) Send(ctx context.Context, cfg map[string]any, item journal.Notification) error {
	var decoded ntfyConfig
	if err := decodeDestination(cfg, &decoded); err != nil {
		return err
	}
	baseURL, err := config.ResolveSecret(decoded.URL)
	if err != nil {
		return fmt.Errorf("resolve ntfy URL: %w", err)
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" {
		return errors.New("ntfy URL must be an HTTPS base URL without user info or query parameters")
	}
	if !validNtfyTopic(decoded.Topic) {
		return errors.New("ntfy topic may contain only letters, numbers, dots, underscores, and dashes")
	}
	if decoded.Priority < 0 || decoded.Priority > 5 {
		return errors.New("ntfy priority must be between 1 and 5")
	}
	title := decoded.Title
	if title == "" {
		if item.Type == journal.EventDigestReady {
			var meta struct {
				Count int `json:"count"`
			}
			_ = json.Unmarshal([]byte(item.PayloadJSON), &meta)
			if meta.Count > 0 {
				title = fmt.Sprintf("db-backup: digest (%d events)", meta.Count)
			} else {
				title = "db-backup: digest"
			}
		} else {
			title = "db-backup: " + item.JobName + " " + item.Status
		}
	}
	var titlePayload map[string]any
	_ = json.Unmarshal([]byte(item.PayloadJSON), &titlePayload)
	title = core.ExpandPlaceholders(title, "ntfy", core.PlaceholderDataFor(item, titlePayload))
	client, err := newHTTPClient(&httpDestinationConfig{TLS: decoded.TLS, Timeout: decoded.Timeout})
	if err != nil {
		return err
	}
	format := core.EffectiveFormat("ntfy", cfg)
	if format != "markdown" && format != "plain" {
		return fmt.Errorf("ntfy format must be markdown or plain, got %q", decoded.Format)
	}
	text, err := destinationText(cfg, item)
	if err != nil {
		return err
	}
	if format == "markdown" {
		if i := strings.Index(text, "\n"); i >= 0 {
			text = "**" + text[:i] + "**" + text[i:]
		} else {
			text = "**" + text + "**"
		}
	}
	endpoint := strings.TrimRight(parsed.String(), "/") + "/" + url.PathEscape(decoded.Topic)
	body := []byte(text)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "text/plain; charset=UTF-8")
	req.Header.Set("Title", title)
	if format == "markdown" {
		req.Header.Set("Markdown", "true")
	}
	req.Header.Set("User-Agent", userAgent)
	if decoded.Priority > 0 {
		req.Header.Set("Priority", strconv.Itoa(decoded.Priority))
	}
	if len(decoded.Tags) > 0 {
		req.Header.Set("Tags", strings.Join(decoded.Tags, ","))
	}
	if decoded.Click != "" {
		req.Header.Set("Click", decoded.Click)
	}
	if decoded.Token != "" {
		token, err := config.ResolveSecret(decoded.Token)
		if err != nil {
			return fmt.Errorf("resolve ntfy token: %w", err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	}
	return performHTTPRequest(ctx, client, req)
}

func validNtfyTopic(topic string) bool {
	if topic == "" {
		return false
	}
	for _, char := range topic {
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' {
			continue
		}
		if !strings.ContainsRune("._-", char) {
			return false
		}
	}
	return true
}
