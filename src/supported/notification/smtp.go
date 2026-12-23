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
	"fmt"
	"strings"
	"sync"
	"text/template"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/license"
	"github.com/nfrastack/db-backup/internal/log"
	core "github.com/nfrastack/db-backup/internal/notification"
)

type smtpDestinationConfig struct {
	Host            string `yaml:"host"`
	Port            int    `yaml:"port"`
	Username        string `yaml:"username,omitempty"`
	Password        string `yaml:"password,omitempty"`
	From            string `yaml:"from"`
	To              any    `yaml:"to"`
	BCC             any    `yaml:"bcc,omitempty"`
	TLS             string `yaml:"tls,omitempty"`
	Subject         string `yaml:"subject,omitempty"`
	Template        string `yaml:"template,omitempty"`
	Format          string `yaml:"format,omitempty"`
	Theme           string `yaml:"theme,omitempty"`
	ThemeCSS        string `yaml:"theme_css,omitempty"`
	DeliveryHeaders bool   `yaml:"delivery_headers,omitempty"`
	HTML            bool   `yaml:"html,omitempty"`
	Footer          string `yaml:"footer,omitempty"`
}

type smtpProvider struct{}

var communitySMTPPresentationWarned sync.Once

func (smtpProvider) Send(ctx context.Context, cfg map[string]any, item journal.Notification) error {
	var decoded smtpDestinationConfig
	if err := decodeDestination(cfg, &decoded); err != nil {
		return err
	}
	to, err := smtpAddressList(decoded.To, "to")
	if err != nil {
		return err
	}
	bcc, err := smtpAddressList(decoded.BCC, "bcc")
	if err != nil {
		return err
	}
	smtpCfg := &config.SMTPConfig{
		Host: decoded.Host, Port: decoded.Port, Username: decoded.Username,
		Password: decoded.Password, From: decoded.From, To: to, BCC: bcc, TLS: decoded.TLS,
		HTML: decoded.HTML, Format: decoded.Format, Theme: decoded.Theme,
		ThemeCSS: decoded.ThemeCSS, Footer: decoded.Footer, DeliveryHeaders: decoded.DeliveryHeaders,
	}
	if license.Edition() == "community" {
		_, custom := cfg["template"]
		if custom || strings.TrimSpace(decoded.Subject) != "" {
			communitySMTPPresentationWarned.Do(func() {
				log.Warn("notifications", "community ignores custom smtp subject and template: they require a Supporter license")
			})
		}
		return core.SendSMTP(ctx, smtpCfg, item)
	}
	return sendRichSMTP(ctx, smtpCfg, cfg, decoded, item)
}

func sendRichSMTP(ctx context.Context, smtpCfg *config.SMTPConfig, cfg map[string]any, decoded smtpDestinationConfig, item journal.Notification) error {
	text, err := destinationText(cfg, item)
	if err != nil {
		return err
	}
	subject, err := smtpSubject(decoded.Subject, item)
	if err != nil {
		return err
	}
	format := core.EffectiveFormat("smtp", cfg)
	if format != "html" && format != "plain" {
		return fmt.Errorf("smtp format must be html or plain, got %q", decoded.Format)
	}
	if format == "html" {
		theme, err := core.ParseSMTPTheme(decoded.Theme, decoded.ThemeCSS)
		if err != nil {
			return err
		}
		_, custom := cfg["template"]
		var document string
		if custom {
			document = core.HTMLWrapText(text, theme)
		} else {
			_, document = core.RenderSMTPHTML(core.DestinationFields(cfg), decoded.Footer, item, theme)
		}
		return core.SendSMTPCustomHTML(ctx, smtpCfg, item, subject, text, document)
	}
	return core.SendSMTPCustom(ctx, smtpCfg, item, subject, text)
}

func smtpAddressList(value any, field string) ([]string, error) {
	if value == nil {
		return nil, nil
	}
	switch typed := value.(type) {
	case string:
		if strings.TrimSpace(typed) == "" {
			return nil, nil
		}
		return []string{typed}, nil
	case []string:
		return typed, nil
	case []any:
		out := make([]string, 0, len(typed))
		for _, entry := range typed {
			address, ok := entry.(string)
			if !ok || strings.TrimSpace(address) == "" {
				return nil, fmt.Errorf("smtp %s must be a list of email addresses", field)
			}
			out = append(out, address)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("smtp %s must be an email address or a list of email addresses", field)
	}
}

func smtpSubject(override string, item journal.Notification) (string, error) {
	if strings.Contains(override, "{{") {
		rendered, err := renderSMTPSubject(override, item)
		if err != nil {
			return "", err
		}
		return rendered, nil
	}
	if strings.TrimSpace(override) != "" {
		var overridePayload map[string]any
		_ = json.Unmarshal([]byte(item.PayloadJSON), &overridePayload)
		return core.ExpandPlaceholders(override, "", core.PlaceholderDataFor(item, overridePayload)), nil
	}
	status := item.Status
	if status == "" {
		status = item.Type
	}
	if item.Type == journal.EventDigestReady {
		var meta struct {
			Count    int    `json:"count"`
			Problems int    `json:"problems"`
			Hosts    string `json:"hosts"`
			Host     string `json:"host"`
		}
		_ = json.Unmarshal([]byte(item.PayloadJSON), &meta)
		switch {
		case meta.Count == 0:
			status = "no new events"
		case meta.Problems > 0:
			status = fmt.Sprintf("%d events, %d failed", meta.Count, meta.Problems)
		default:
			status = fmt.Sprintf("%d events, all succeeded", meta.Count)
		}
		label := "db-backup"
		host := strings.TrimSpace(meta.Hosts)
		if host == "" {
			host = strings.TrimSpace(meta.Host)
		}
		if host != "" {
			label = "db-backup [" + host + "]"
		}
		return label + ": digest " + status, nil
	}
	subject := "db-backup: " + item.JobName + " " + status
	var payload struct {
		Host string `json:"host"`
	}
	_ = json.Unmarshal([]byte(item.PayloadJSON), &payload)
	if strings.TrimSpace(payload.Host) != "" {
		subject = "db-backup [" + strings.TrimSpace(payload.Host) + "]: " + item.JobName + " " + status
	}
	return subject, nil
}

func renderSMTPSubject(raw string, item journal.Notification) (string, error) {
	messageTemplate, err := template.New("smtp-subject").Option("missingkey=error").Funcs(template.FuncMap{
		"json": func(value any) (string, error) {
			data, err := json.Marshal(value)
			return string(data), err
		},
	}).Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse smtp subject template: %w", err)
	}
	var rendered strings.Builder
	if err := messageTemplate.Execute(&rendered, notificationTemplateData(nil, item)); err != nil {
		return "", fmt.Errorf("render smtp subject template: %w", err)
	}
	// Subjects are plain-text headers on every channel: strip formatting.
	var subjectPayload map[string]any
	_ = json.Unmarshal([]byte(item.PayloadJSON), &subjectPayload)
	return core.ExpandPlaceholders(rendered.String(), "", core.PlaceholderDataFor(item, subjectPayload)), nil
}
