// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package notification

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/database/common"
	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/license"
)

func SendSMTP(ctx context.Context, cfg *config.SMTPConfig, item journal.Notification) error {
	if cfg == nil {
		return errors.New("smtp config is required")
	}
	host := strings.TrimSpace(cfg.Host)
	if host == "" {
		return errors.New("smtp host is required")
	}
	from, err := mail.ParseAddress(cfg.From)
	if err != nil || from.Address == "" {
		return errors.New("smtp from must be a valid email address")
	}
	if len(cfg.To) == 0 {
		return errors.New("smtp requires at least one recipient")
	}
	toAddresses := make([]string, 0, len(cfg.To))
	for _, raw := range cfg.To {
		address, err := mail.ParseAddress(raw)
		if err != nil || address.Address == "" {
			return errors.New("smtp recipient must be a valid email address")
		}
		toAddresses = append(toAddresses, address.Address)
	}
	bccAddresses := make([]string, 0, len(cfg.BCC))
	for _, raw := range cfg.BCC {
		address, err := mail.ParseAddress(raw)
		if err != nil || address.Address == "" {
			return errors.New("smtp bcc recipient must be a valid email address")
		}
		bccAddresses = append(bccAddresses, address.Address)
	}
	recipients := append(append(make([]string, 0, len(toAddresses)+len(bccAddresses)), toAddresses...), bccAddresses...)
	mode := strings.ToLower(strings.TrimSpace(cfg.TLS))
	switch mode {
	case "", "starttls":
		mode = "starttls"
	case "tls", "ssl", "implicit":
		mode = "tls"
	default:
		return fmt.Errorf("unsupported smtp TLS mode %q", cfg.TLS)
	}
	port := cfg.Port
	if port == 0 {
		if mode == "tls" {
			port = 465
		} else {
			port = 587
		}
	}
	if port < 1 || port > 65535 {
		return errors.New("smtp port must be between 1 and 65535")
	}
	tlsCfg, err := common.BuildTLSConfig(cfg.TLSConfig)
	if err != nil {
		return fmt.Errorf("build smtp TLS config: %w", err)
	}
	if tlsCfg == nil {
		tlsCfg = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	tlsCfg.ServerName = host

	timeout := 10 * time.Second
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	deadline := time.Now().Add(timeout)
	if contextDeadline, ok := ctx.Deadline(); ok && contextDeadline.Before(deadline) {
		deadline = contextDeadline
	}
	address := net.JoinHostPort(host, strconv.Itoa(port))
	dialer := &net.Dialer{}
	var conn net.Conn
	if mode == "tls" {
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: tlsCfg}).DialContext(ctx, "tcp", address)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", address)
	}
	if err != nil {
		return fmt.Errorf("connect smtp server: %w", err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(deadline); err != nil {
		return fmt.Errorf("set smtp deadline: %w", err)
	}
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return fmt.Errorf("open smtp client: %w", err)
	}
	defer client.Close()
	if err := client.Hello("localhost"); err != nil {
		return fmt.Errorf("smtp greeting: %w", err)
	}
	if mode == "starttls" {
		if err := client.StartTLS(tlsCfg); err != nil {
			return fmt.Errorf("smtp starttls: %w", err)
		}
	}
	if cfg.Username != "" {
		password := ""
		if cfg.Password != "" {
			password, err = config.ResolveSecret(cfg.Password)
			if err != nil {
				return fmt.Errorf("resolve smtp password: %w", err)
			}
		}
		if password == "" {
			return errors.New("smtp password is required when username is configured")
		}
		if err := client.Auth(smtp.PlainAuth("", cfg.Username, password, host)); err != nil {
			return fmt.Errorf("smtp authentication: %w", err)
		}
	}
	if err := client.Mail(from.Address); err != nil {
		return fmt.Errorf("smtp mail from: %w", err)
	}
	for _, recipient := range recipients {
		if err := client.Rcpt(recipient); err != nil {
			return fmt.Errorf("smtp recipient: %w", err)
		}
	}
	writer, err := client.Data()
	if err != nil {
		return fmt.Errorf("smtp data: %w", err)
	}
	if _, err := writer.Write(smtpMessage(cfg, item, toAddresses)); err != nil {
		writer.Close()
		return fmt.Errorf("write smtp message: %w", err)
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("finish smtp message: %w", err)
	}
	return nil
}

func smtpMessage(cfg *config.SMTPConfig, item journal.Notification, recipients []string) []byte {
	status := item.Status
	if status == "" {
		status = item.Type
	}
	subject := cleanSMTPField("db-backup: " + item.JobName + " " + status)
	var body strings.Builder
	fmt.Fprintf(&body, "db-backup: %s %s\n\n", cleanSMTPField(item.JobName), cleanSMTPField(status))
	if item.RunID != "" {
		fmt.Fprintf(&body, "Run: %s\n", cleanSMTPField(item.RunID))
	}
	if !item.OccurredAt.IsZero() {
		fmt.Fprintf(&body, "Time: %s\n", item.OccurredAt.Format(time.RFC3339))
	}
	if item.TaskName != "" {
		fmt.Fprintf(&body, "Task: %s\n", cleanSMTPField(item.TaskName))
	}
	var payload struct {
		Category string `json:"category"`
		Message  string `json:"message"`
	}
	if json.Unmarshal([]byte(item.PayloadJSON), &payload) == nil {
		if payload.Message != "" {
			fmt.Fprintf(&body, "Error: %s\n", cleanSMTPField(payload.Message))
		} else if payload.Category != "" {
			fmt.Fprintf(&body, "Error category: %s\n", cleanSMTPField(payload.Category))
		}
	}
	from, _ := mail.ParseAddress(cfg.From)
	message := "From: " + from.Address + "\r\n" +
		"To: " + strings.Join(recipients, ", ") + "\r\n" +
		"Subject: " + subject + "\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=UTF-8\r\n\r\n" +
		body.String() + smtpBranding(license.Edition()) + "\r\n"
	return []byte(message)
}

func smtpBranding(edition string) string {
	if edition == "supported" {
		return "\n--\ndb-backup Supporter\nhttps://nfrastack.com/db-backup\n"
	}
	return "\n--\n" +
		"db-backup Community\n" +
		"https://nfrastack.com/db-backup\n" +
		"Documentation: https://nfrastack.com/db-backup/guides/quickstart\n" +
		"Support: https://nfrastack.com/db-backup/support\n" +
		"Supporter adds routing, quiet hours, digests, and advanced notification providers.\n" +
		"https://nfrastack.com/db-backup/license/buy\n"
}

func cleanSMTPField(value string) string {
	value = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' {
			return ' '
		}
		return r
	}, strings.TrimSpace(value))
	if len(value) > 1000 {
		value = value[:1000]
	}
	return value
}
