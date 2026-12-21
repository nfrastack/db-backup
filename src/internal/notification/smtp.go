// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package notification

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/database/common"
	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/license"
	"github.com/nfrastack/db-backup/internal/log"
)

func smtpFormat(cfg *config.SMTPConfig) (string, error) {
	format := strings.ToLower(strings.TrimSpace(cfg.Format))
	if format == "" {
		if cfg.HTML {
			format = "html"
		} else {
			format = "plain"
		}
	}
	if format != "html" && format != "plain" {
		return "", fmt.Errorf("smtp format must be html or plain, got %q", cfg.Format)
	}
	return format, nil
}

func SendSMTP(ctx context.Context, cfg *config.SMTPConfig, item journal.Notification) error {
	cfg = communitySMTPConfig(cfg)
	toAddresses, bccAddresses, err := parseSMTPRecipients(cfg)
	if err != nil {
		return err
	}
	format, err := smtpFormat(cfg)
	if err != nil {
		return err
	}
	if format == "html" {
		status := item.Status
		if status == "" {
			status = item.Type
		}
		theme, err := ParseSMTPTheme(cfg.Theme, cfg.ThemeCSS)
		if err != nil {
			return err
		}
		subject, document := RenderSMTPHTML(cfg.Fields, cfg.Footer, item, theme)
		payload := parseSMTPPayload(item)
		text := smtpTextBody(cfg, item, payload, status)
		return transmitSMTP(ctx, cfg, toAddresses, bccAddresses, smtpMultipartMessage(cfg, item, toAddresses, subject, text, document))
	}
	return transmitSMTP(ctx, cfg, toAddresses, bccAddresses, smtpMessage(cfg, item, toAddresses))
}

func SendSMTPCustom(ctx context.Context, cfg *config.SMTPConfig, item journal.Notification, subject, body string) error {
	toAddresses, bccAddresses, err := parseSMTPRecipients(cfg)
	if err != nil {
		return err
	}
	return transmitSMTP(ctx, cfg, toAddresses, bccAddresses, smtpCustomMessage(cfg, item, toAddresses, subject, body))
}

func SendSMTPCustomHTML(ctx context.Context, cfg *config.SMTPConfig, item journal.Notification, subject, body, document string) error {
	toAddresses, bccAddresses, err := parseSMTPRecipients(cfg)
	if err != nil {
		return err
	}
	return transmitSMTP(ctx, cfg, toAddresses, bccAddresses, smtpMultipartMessage(cfg, item, toAddresses, subject, body, document))
}

func smtpIdentityHeaders(item journal.Notification, from string) (date, messageID string) {
	when := item.OccurredAt
	if when.IsZero() {
		when = time.Now()
	}
	date = when.Format("Mon, 02 Jan 2006 15:04:05 -0700")
	domain := "db-backup.local"
	if addr, err := mail.ParseAddress(from); err == nil {
		if i := strings.LastIndex(addr.Address, "@"); i >= 0 && i+1 < len(addr.Address) {
			domain = addr.Address[i+1:]
		}
	}
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return date, fmt.Sprintf("<%d@%s>", time.Now().UnixNano(), domain)
	}
	return date, fmt.Sprintf("<%s@%s>", hex.EncodeToString(random[:]), domain)
}

func smtpDeliveryHeaders(item journal.Notification, format, theme string) string {
	headers := ""
	if item.EventKey != "" {
		headers += "X-DBB-Event-Id: " + cleanSMTPField(item.EventKey) + "\r\n"
	}
	if format != "" {
		headers += "X-DBB-Format: " + cleanSMTPField(format) + "\r\n"
	}
	if format == "html" && strings.TrimSpace(theme) != "" {
		headers += "X-DBB-Theme: " + cleanSMTPField(theme) + "\r\n"
	}
	return headers
}

func smtpCustomMessage(cfg *config.SMTPConfig, item journal.Notification, recipients []string, subject, body string) []byte {
	from, _ := mail.ParseAddress(cfg.From)
	date, messageID := smtpIdentityHeaders(item, cfg.From)
	format, _ := smtpFormat(cfg)
	headers := ""
	if cfg.DeliveryHeaders {
		headers = smtpDeliveryHeaders(item, format, cfg.Theme)
	}
	message := "From: " + from.Address + "\r\n" +
		"To: " + strings.Join(recipients, ", ") + "\r\n" +
		"Subject: " + cleanSMTPField(subject) + "\r\n" +
		"Date: " + date + "\r\n" +
		"Message-ID: " + messageID + "\r\n" +
		headers +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=UTF-8\r\n\r\n" +
		strings.ReplaceAll(body, "\r", "") + "\r\n"
	return []byte(message)
}

var communitySMTPWarnOnce sync.Once

func communitySMTPConfig(cfg *config.SMTPConfig) *config.SMTPConfig {
	if cfg == nil || license.Edition() != "community" {
		return cfg
	}
	if len(cfg.Fields) == 0 {
		return cfg
	}
	communitySMTPWarnOnce.Do(func() {
		log.Warn("notifications", "community ignores custom smtp fields: field selection requires a supporter license")
	})
	stripped := *cfg
	stripped.Fields = nil
	return &stripped
}

func parseSMTPRecipients(cfg *config.SMTPConfig) (toAddresses, bccAddresses []string, err error) {
	if cfg == nil {
		return nil, nil, errors.New("smtp config is required")
	}
	host := strings.TrimSpace(cfg.Host)
	if host == "" {
		return nil, nil, errors.New("smtp host is required")
	}
	from, err := mail.ParseAddress(cfg.From)
	if err != nil || from.Address == "" {
		return nil, nil, errors.New("smtp from must be a valid email address")
	}
	if len(cfg.To) == 0 {
		return nil, nil, errors.New("smtp requires at least one recipient")
	}
	toAddresses = make([]string, 0, len(cfg.To))
	for _, raw := range cfg.To {
		address, err := mail.ParseAddress(raw)
		if err != nil || address.Address == "" {
			return nil, nil, errors.New("smtp recipient must be a valid email address")
		}
		toAddresses = append(toAddresses, address.Address)
	}
	bccAddresses = make([]string, 0, len(cfg.BCC))
	for _, raw := range cfg.BCC {
		address, err := mail.ParseAddress(raw)
		if err != nil || address.Address == "" {
			return nil, nil, errors.New("smtp bcc recipient must be a valid email address")
		}
		bccAddresses = append(bccAddresses, address.Address)
	}
	return toAddresses, bccAddresses, nil
}

func transmitSMTP(ctx context.Context, cfg *config.SMTPConfig, toAddresses, bccAddresses []string, message []byte) error {
	host, err := config.ResolveSecret(strings.TrimSpace(cfg.Host))
	if err != nil {
		return fmt.Errorf("resolve smtp host: %w", err)
	}
	host = strings.TrimSpace(host)
	from, _ := mail.ParseAddress(cfg.From)
	recipients := append(append(make([]string, 0, len(toAddresses)+len(bccAddresses)), toAddresses...), bccAddresses...)
	mode := strings.ToLower(strings.TrimSpace(cfg.TLS))
	switch mode {
	case "", "starttls":
		mode = "starttls"
	case "tls", "ssl", "implicit":
		mode = "tls"
	case "none", "plain", "plaintext":
		mode = "none"
	default:
		return fmt.Errorf("unsupported smtp TLS mode %q", cfg.TLS)
	}
	port := cfg.Port
	if port == 0 {
		switch mode {
		case "tls":
			port = 465
		case "none":
			port = 25
		default:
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
	started := time.Now()
	var conn net.Conn
	if mode == "tls" {
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: tlsCfg}).DialContext(ctx, "tcp", address)
		if err == nil {
			if tlsConn, ok := conn.(*tls.Conn); ok {
				state := tlsConn.ConnectionState()
				log.Trace("notifications", "smtp connected", "host", host, "port", port, "tls", "implicit", "tls_version", tlsVersionName(state.Version), "cipher", fmt.Sprintf("%04x", state.CipherSuite), "duration_ms", time.Since(started).Milliseconds())
			}
		}
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", address)
	}
	if err != nil {
		log.Trace("notifications", "smtp connect failed", "host", host, "port", port, "tls", mode, "duration_ms", time.Since(started).Milliseconds(), "error", err.Error())
		return fmt.Errorf("connect smtp server: %w", err)
	}
	if mode != "tls" {
		log.Trace("notifications", "smtp connected", "host", host, "port", port, "tls", mode, "duration_ms", time.Since(started).Milliseconds())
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
			log.Trace("notifications", "smtp starttls failed", "host", host, "duration_ms", time.Since(started).Milliseconds(), "error", err.Error())
			return fmt.Errorf("smtp starttls: %w", err)
		}
		if tlsConn, ok := conn.(*tls.Conn); ok {
			state := tlsConn.ConnectionState()
			log.Trace("notifications", "smtp starttls ok", "host", host, "tls_version", tlsVersionName(state.Version), "cipher", fmt.Sprintf("%04x", state.CipherSuite), "duration_ms", time.Since(started).Milliseconds())
		}
	}
	if cfg.Username != "" {
		username, err := config.ResolveSecret(cfg.Username)
		if err != nil {
			return fmt.Errorf("resolve smtp username: %w", err)
		}
		username = strings.TrimSpace(username)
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
		if err := client.Auth(smtp.PlainAuth("", username, password, host)); err != nil {
			log.Trace("notifications", "smtp auth failed", "host", host, "username", username, "duration_ms", time.Since(started).Milliseconds(), "error", err.Error())
			return fmt.Errorf("smtp authentication: %w", err)
		}
		log.Trace("notifications", "smtp auth ok", "host", host, "username", username, "duration_ms", time.Since(started).Milliseconds())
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
	if _, err := writer.Write(message); err != nil {
		writer.Close()
		return fmt.Errorf("write smtp message: %w", err)
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("finish smtp message: %w", err)
	}
	log.Trace("notifications", "smtp sent", "host", host, "port", port, "recipients", len(recipients), "duration_ms", time.Since(started).Milliseconds())
	return nil
}

// smtpPayload carries the notification fields rendered into SMTP bodies.
type smtpPayload struct {
	Category    string `json:"category"`
	Message     string `json:"message"`
	Test        bool   `json:"test"`
	Profile     string `json:"profile"`
	Host        string `json:"host"`
	Duration    string `json:"duration"`
	SizeBytes   int64  `json:"size_bytes"`
	Jobs        int    `json:"jobs"`
	Runs        int    `json:"runs"`
	Hosts       string `json:"hosts"`
	FailedTask  string `json:"failed_task"`
	FailedTasks int    `json:"failed_tasks"`
	Since       string `json:"since"`
	Until       string `json:"until"`
}

func parseSMTPPayload(item journal.Notification) smtpPayload {
	var payload smtpPayload
	_ = json.Unmarshal([]byte(item.PayloadJSON), &payload)
	return payload
}

func smtpMessage(cfg *config.SMTPConfig, item journal.Notification, recipients []string) []byte {
	status := item.Status
	if status == "" {
		status = item.Type
	}
	payload := parseSMTPPayload(item)
	subject := smtpSubject(item, digestHostLabel(payload), status, item.Type == journal.EventDigestReady)
	text := smtpTextBody(cfg, item, payload, status)
	from, _ := mail.ParseAddress(cfg.From)
	date, messageID := smtpIdentityHeaders(item, cfg.From)
	format, _ := smtpFormat(cfg)
	headers := ""
	if cfg.DeliveryHeaders {
		headers = smtpDeliveryHeaders(item, format, "")
	}
	message := "From: " + from.Address + "\r\n" +
		"To: " + strings.Join(recipients, ", ") + "\r\n" +
		"Subject: " + subject + "\r\n" +
		"Date: " + date + "\r\n" +
		"Message-ID: " + messageID + "\r\n" +
		headers +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=UTF-8\r\n\r\n" +
		text + "\r\n"
	return []byte(message)
}

func smtpTextBody(cfg *config.SMTPConfig, item journal.Notification, payload smtpPayload, status string) string {
	community := license.Edition() == "community"
	isDigest := item.Type == journal.EventDigestReady
	isRun := item.Type == journal.EventRunSucceeded || item.Type == journal.EventRunFailed
	window := FormatWindow(payload.Since, payload.Until)
	var digestCount, digestProblems int
	if isDigest {
		var meta struct {
			Count    int `json:"count"`
			Problems int `json:"problems"`
		}
		_ = json.Unmarshal([]byte(item.PayloadJSON), &meta)
		digestCount, digestProblems = meta.Count, meta.Problems
	}
	var body strings.Builder
	var bodyFields map[string]bool
	if cfg != nil && !community {
		bodyFields = cfg.Fields
	}
	show := func(key string) bool { return FieldShown(bodyFields, key) }
	if community {
		if isDigest {
			if digestCount == 0 {
				fmt.Fprintf(&body, "Digest: no new events\n")
			} else if digestProblems > 0 {
				fmt.Fprintf(&body, "Digest: %d events, %d failed\n", digestCount, digestProblems)
			} else {
				fmt.Fprintf(&body, "Digest: %d events, all succeeded\n", digestCount)
			}
			if digestCount > 0 && (payload.Jobs > 0 || payload.Runs > 0) {
				fmt.Fprintf(&body, "Collected from %d %s in %d %s\n", payload.Jobs, pluralNoun(payload.Jobs, "job"), payload.Runs, pluralNoun(payload.Runs, "run"))
			}
			if window := FormatWindow(payload.Since, payload.Until); window != "" && show("window") {
				fmt.Fprintf(&body, "Window: %s\n", cleanSMTPField(window))
			}
		} else {
			fmt.Fprintf(&body, "Job: %s\n", cleanSMTPField(item.JobName))
			fmt.Fprintf(&body, "Event: %s\n", cleanSMTPField(item.Type))
		}
		if show("time") && !item.OccurredAt.IsZero() {
			fmt.Fprintf(&body, "Time: %s\n", cleanSMTPField(item.OccurredAt.Local().Format("2006-01-02 15:04:05 MST")))
		}
		if payload.Test && !isDigest && payload.Profile != "" && show("profile") {
			fmt.Fprintf(&body, "Profile: %s (smtp)\n", cleanSMTPField(payload.Profile))
		}
		if payload.Host != "" && show("host") {
			fmt.Fprintf(&body, "Host: %s\n", cleanSMTPField(payload.Host))
		}
	} else if isDigest {
		smtpDigestBody(&body, item, payload.Message, digestCount, digestProblems, window, bodyFields, payload.Jobs, payload.Runs, payload.Hosts)
	} else if payload.Test {
		fmt.Fprintf(&body, "Notification test %s: %s via smtp\n", cleanSMTPField(status), cleanSMTPField(item.JobName))
		if payload.Profile != "" && show("profile") {
			fmt.Fprintf(&body, "\nProfile: %s\n", cleanSMTPField(payload.Profile))
		}
		if payload.Host != "" && show("host") {
			fmt.Fprintf(&body, "Host: %s\n", cleanSMTPField(payload.Host))
		}
		if show("time") && !item.OccurredAt.IsZero() {
			fmt.Fprintf(&body, "Time: %s\n", cleanSMTPField(item.OccurredAt.Local().Format("2006-01-02 15:04:05 MST")))
		}
		fmt.Fprintf(&body, "\nThis is a test of the notification backend. No other operations were performed.\n")
	} else if isRun {
		outcome := "succeeded"
		if item.Type == journal.EventRunFailed {
			outcome = "failed"
		}
		jobLine := "Backup " + outcome + ": " + item.JobName
		if item.Engine != "" {
			jobLine += " (" + item.Engine + ")"
		}
		fmt.Fprintf(&body, "%s\n", cleanSMTPField(jobLine))
		if show("job") {
			fmt.Fprintf(&body, "Job: %s\n", cleanSMTPField(item.JobName))
		}
		if show("error") && payload.Message != "" && item.Type == journal.EventRunFailed {
			fmt.Fprintf(&body, "\nError: %s\n", cleanSMTPField(payload.Message))
		} else if show("error") && payload.Category != "" && item.Type == journal.EventRunFailed {
			fmt.Fprintf(&body, "\nError category: %s\n", cleanSMTPField(payload.Category))
		}
		if show("failed_task") && payload.FailedTask != "" {
			fmt.Fprintf(&body, "Failed task: %s\n", cleanSMTPField(payload.FailedTask))
			if payload.FailedTasks > 1 {
				fmt.Fprintf(&body, "(+%d more failed tasks)\n", payload.FailedTasks-1)
			}
		}
		if show("duration") && payload.Duration != "" {
			fmt.Fprintf(&body, "Duration: %s\n", cleanSMTPField(payload.Duration))
		}
		if show("size") && payload.SizeBytes > 0 {
			fmt.Fprintf(&body, "Size: %s\n", FormatBytes(payload.SizeBytes))
		}
		if show("task") && item.TaskName != "" {
			fmt.Fprintf(&body, "Task: %s\n", cleanSMTPField(item.TaskName))
		}
		if show("run") && item.RunID != "" {
			fmt.Fprintf(&body, "Run: %s\n", cleanSMTPField(item.RunID))
		}
		if show("engine") && item.Engine != "" {
			fmt.Fprintf(&body, "Engine: %s\n", cleanSMTPField(item.Engine))
		}
		if show("host") && payload.Host != "" {
			fmt.Fprintf(&body, "Host: %s\n", cleanSMTPField(payload.Host))
		}
		if show("time") && !item.OccurredAt.IsZero() {
			fmt.Fprintf(&body, "Time: %s\n", cleanSMTPField(item.OccurredAt.Local().Format("2006-01-02 15:04:05 MST")))
		}
	} else {
		fmt.Fprintf(&body, "Job: %s\n", cleanSMTPField(item.JobName))
		fmt.Fprintf(&body, "Event: %s\n", cleanSMTPField(item.Type))
		if show("run") && item.RunID != "" {
			fmt.Fprintf(&body, "Run: %s\n", cleanSMTPField(item.RunID))
		}
		if show("task") && item.TaskName != "" {
			fmt.Fprintf(&body, "Task: %s\n", cleanSMTPField(item.TaskName))
		}
		if show("time") && !item.OccurredAt.IsZero() {
			fmt.Fprintf(&body, "Time: %s\n", cleanSMTPField(item.OccurredAt.Local().Format("2006-01-02 15:04:05 MST")))
		}
		if show("host") && payload.Host != "" {
			fmt.Fprintf(&body, "Host: %s\n", cleanSMTPField(payload.Host))
		}
		if show("error") && payload.Message != "" {
			fmt.Fprintf(&body, "Error: %s\n", cleanSMTPField(payload.Message))
		} else if show("error") && payload.Category != "" {
			fmt.Fprintf(&body, "Error category: %s\n", cleanSMTPField(payload.Category))
		}
	}
	if payload.Test && community {
		fmt.Fprintf(&body, "\nThis is a test delivery of the smtp notification backend.\n")
	}
	footer := TrailerText(payload.Test)
	if footer != "" {
		fmt.Fprintf(&body, "\n%s\n", footer)
	}
	if cfg != nil && strings.TrimSpace(cfg.Footer) != "" {
		var raw map[string]any
		_ = json.Unmarshal([]byte(item.PayloadJSON), &raw)
		custom := ExpandPlaceholders(cfg.Footer, "smtp", PlaceholderDataFor(item, raw))
		fmt.Fprintf(&body, "\n%s\n", strings.TrimSpace(custom))
	}
	return body.String()
}

func digestHostLabel(payload smtpPayload) string {
	if payload.Hosts != "" {
		return payload.Hosts
	}
	return payload.Host
}

func smtpSubject(item journal.Notification, host, status string, isDigest bool) string {
	if isDigest {
		var meta struct {
			Count    int `json:"count"`
			Problems int `json:"problems"`
		}
		_ = json.Unmarshal([]byte(item.PayloadJSON), &meta)
		label := "db-backup"
		if strings.TrimSpace(host) != "" {
			label += " [" + strings.TrimSpace(host) + "]"
		}
		switch {
		case meta.Count == 0:
			return cleanSMTPField(label + ": digest (no new events)")
		case meta.Problems > 0:
			return cleanSMTPField(fmt.Sprintf("%s: digest (%d events, %d failed)", label, meta.Count, meta.Problems))
		default:
			return cleanSMTPField(fmt.Sprintf("%s: digest (%d events, all succeeded)", label, meta.Count))
		}
	}
	if strings.TrimSpace(host) != "" {
		return cleanSMTPField("db-backup [" + strings.TrimSpace(host) + "]: " + item.JobName + " " + status)
	}
	return cleanSMTPField("db-backup: " + item.JobName + " " + status)
}

func smtpDigestBody(body *strings.Builder, item journal.Notification, summary string, count, problems int, window string, fields map[string]bool, jobs, runs int, hosts string) {
	if count == 0 {
		fmt.Fprintf(body, "Backup digest: no new events\n")
	} else if problems > 0 {
		fmt.Fprintf(body, "Backup digest: %d %s across %d events\n", problems, pluralNoun(problems, "problem"), count)
	} else {
		fmt.Fprintf(body, "Backup digest: %d events, all succeeded\n", count)
	}
	if count > 0 && (jobs > 0 || runs > 0) {
		fmt.Fprintf(body, "Collected from %d %s in %d %s\n", jobs, pluralNoun(jobs, "job"), runs, pluralNoun(runs, "run"))
	}
	if hosts != "" && FieldShown(fields, "host") {
		label := "Host"
		if strings.Contains(hosts, ", ") {
			label = "Hosts"
		}
		fmt.Fprintf(body, "%s: %s\n", label, cleanSMTPField(hosts))
	}
	if window != "" && FieldShown(fields, "window") {
		fmt.Fprintf(body, "Window: %s\n", cleanSMTPField(window))
	}
	if strings.TrimSpace(summary) != "" && FieldShown(fields, "summary") {
		fmt.Fprintf(body, "\n%s\n", strings.ReplaceAll(strings.TrimSpace(PrefixDigestStatus(summary)), "\r", ""))
	}
	if showDuration, showSize := FieldShown(fields, "duration"), FieldShown(fields, "size"); showDuration || showSize {
		var raw map[string]any
		if json.Unmarshal([]byte(item.PayloadJSON), &raw) == nil {
			if stats := ParseDigestJobStats(raw); len(stats) > 0 {
				if usage := FormatDigestUsage(stats, showDuration, showSize); usage != "" {
					fmt.Fprintf(body, "\nTime spent / final size:\n%s\n", usage)
				}
			}
		}
	}
	if FieldShown(fields, "time") && !item.OccurredAt.IsZero() {
		fmt.Fprintf(body, "Sent: %s\n", cleanSMTPField(item.OccurredAt.Local().Format("2006-01-02 15:04:05 MST")))
	}
}

func pluralNoun(count int, singular string) string {
	if count == 1 {
		return singular
	}
	return singular + "s"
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
