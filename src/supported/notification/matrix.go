// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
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
	"html"
	"net/http"
	"net/url"
	"strings"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
	core "github.com/nfrastack/db-backup/internal/notification"
)

type matrixConfig struct {
	URL     string            `yaml:"url"`
	Room    string            `yaml:"room"`
	Token   string            `yaml:"token"`
	Format  string            `yaml:"format"`
	TLS     *config.TLSConfig `yaml:"tls"`
	Timeout string            `yaml:"timeout"`
}

type matrixProvider struct{}

func (matrixProvider) Send(ctx context.Context, cfg map[string]any, item journal.Notification) error {
	var decoded matrixConfig
	if err := decodeDestination(cfg, &decoded); err != nil {
		return err
	}
	baseURL, err := config.ResolveSecret(decoded.URL)
	if err != nil {
		return fmt.Errorf("resolve matrix homeserver url: %w", err)
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil {
		return errors.New("matrix homeserver url must be an https base url without user info")
	}
	room, err := config.ResolveSecret(decoded.Room)
	if err != nil {
		return fmt.Errorf("resolve matrix room: %w", err)
	}
	room = strings.TrimSpace(room)
	if !strings.HasPrefix(room, "!") || !strings.Contains(room, ":") {
		return errors.New("matrix room must be a room id like !abc:example.org")
	}
	token, err := config.ResolveSecret(decoded.Token)
	if err != nil {
		return fmt.Errorf("resolve matrix access token: %w", err)
	}
	if strings.TrimSpace(token) == "" {
		return errors.New("matrix access token is required")
	}
	text, err := destinationText(cfg, item)
	if err != nil {
		return err
	}
	endpoint := strings.TrimRight(parsed.String(), "/") + "/_matrix/client/v3/rooms/" +
		url.PathEscape(room) + "/send/m.room.message/" + url.PathEscape(item.EventKey)
	query := url.Values{}
	query.Set("access_token", token)
	format := strings.ToLower(strings.TrimSpace(decoded.Format))
	if format == "" {
		format = "html"
	}
	if format != "html" && format != "plain" {
		return fmt.Errorf("matrix format must be html or plain, got %q", decoded.Format)
	}
	var formatted strings.Builder
	rawParts := strings.SplitN(text, "\n", 2)
	formatted.WriteString("<strong>" + html.EscapeString(core.StripMarkdownMarkers(rawParts[0])) + "</strong>")
	if len(rawParts) > 1 {
		lines := strings.Split(core.MarkdownToHTMLInline(rawParts[1]), "\n")
		for len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		rendered := make([]string, 0, len(lines))
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			if rest, ok := strings.CutPrefix(trimmed, "[OK] "); ok {
				rendered = append(rendered, "<font color=\"#16a34a\">\u2705 OK</font> "+rest)
				continue
			}
			if rest, ok := strings.CutPrefix(trimmed, "[FAIL] "); ok {
				rendered = append(rendered, "<font color=\"#dc2626\">\u274C FAIL</font> "+rest)
				continue
			}
			if detail, isDetail := strings.CutPrefix(trimmed, "failed: "); isDetail && strings.HasPrefix(line, " ") {
				rendered = append(rendered, "<font color=\"#dc2626\">"+detail+"</font>")
				continue
			}
			if rest, ok := strings.CutPrefix(line, "Error: "); ok {
				rendered = append(rendered, "Error: <code>"+rest+"</code>")
				continue
			}
			rendered = append(rendered, line)
		}
		if len(rendered) > 0 {
			formatted.WriteString("<br>" + strings.Join(rendered, "<br>"))
		}
	}
	message := map[string]string{"msgtype": "m.text", "body": text}
	if format == "html" {
		message["format"] = "org.matrix.custom.html"
		message["formatted_body"] = formatted.String()
	}
	body, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("marshal matrix message: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint+"?"+query.Encode(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	client, err := newHTTPClient(&httpDestinationConfig{TLS: decoded.TLS, Timeout: decoded.Timeout})
	if err != nil {
		return err
	}
	return performHTTPRequest(ctx, client, req)
}
