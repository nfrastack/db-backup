// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package notification

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/license"
)

const maxCustomCSS = 16384

type htmlPalette struct {
	bg, title, text, textDim, border, red string
	metaBg, codeBg, badgeText             string
}

var nfrastackPalette = htmlPalette{
	bg: "#020a02", title: "#ffb000", text: "#3ddc3d", textDim: "#5cff5c",
	border: "#2ab02a", red: "#dc2626",
	metaBg: "rgba(13,90,13,0.4)", codeBg: "rgba(13,90,13,0.55)", badgeText: "#020a02",
}

var plainPalette = htmlPalette{
	bg: "#ffffff", title: "#111827", text: "#1f2937", textDim: "#374151",
	border: "#d1d5db", red: "#b91c1c",
	metaBg: "#f3f4f6", codeBg: "#f3f4f6", badgeText: "#ffffff",
}

var modernPalette = htmlPalette{
	bg: "#ffffff", title: "#1e293b", text: "#334155", textDim: "#475569",
	border: "#cbd5e1", red: "#b91c1c",
	metaBg: "#f1f5f9", codeBg: "#f1f5f9", badgeText: "#ffffff",
}

type SMTPTheme struct {
	Name    string
	Palette htmlPalette
	CSS     string
}

func ParseSMTPTheme(name, css string) (SMTPTheme, error) {
	normalized := strings.ToLower(strings.TrimSpace(name))
	if normalized == "" || normalized == "default" {
		normalized = "retro"
	}
	var palette htmlPalette
	switch normalized {
	case "retro":
		palette = nfrastackPalette
	case "clean":
		palette = plainPalette
	case "modern":
		palette = modernPalette
	case "custom":
		palette = plainPalette
	default:
		return SMTPTheme{}, fmt.Errorf("unknown smtp theme %q (want retro, clean, modern or custom)", name)
	}
	if strings.TrimSpace(css) != "" {
		resolved, err := config.ResolveSecret(css)
		if err != nil {
			return SMTPTheme{}, fmt.Errorf("resolve smtp css: %w", err)
		}
		css = strings.TrimSpace(resolved)
	}
	if normalized == "custom" && css == "" {
		return SMTPTheme{}, errors.New("smtp theme custom requires theme_css")
	}
	if css != "" {
		if license.Edition() == "community" {
			return SMTPTheme{}, errors.New("custom smtp css requires a supporter license")
		}
		if strings.Contains(strings.ToLower(css), "</style") {
			return SMTPTheme{}, errors.New("custom smtp css must not contain </style>")
		}
		if len(css) > maxCustomCSS {
			return SMTPTheme{}, fmt.Errorf("custom smtp css exceeds %d characters", maxCustomCSS)
		}
	}
	return SMTPTheme{Name: normalized, Palette: palette, CSS: css}, nil
}

func RenderSMTPHTML(fields map[string]bool, footer string, item journal.Notification, theme SMTPTheme) (subject, document string) {
	payload := parseSMTPPayload(item)
	status := item.Status
	if status == "" {
		status = item.Type
	}
	community := license.Edition() == "community"
	isDigest := item.Type == journal.EventDigestReady
	isRun := item.Type == journal.EventRunSucceeded || item.Type == journal.EventRunFailed
	subject = smtpSubject(item, digestHostLabel(payload), status, isDigest)
	if community {
		fields = nil
	}
	show := func(key string) bool { return FieldShown(fields, key) }

	timeStr := ""
	if !item.OccurredAt.IsZero() {
		timeStr = item.OccurredAt.Local().Format("2006-01-02 15:04:05 MST")
	}
	window := FormatWindow(payload.Since, payload.Until)

	title := ""
	badge := ""
	badgeRed := false
	var rows [][2]string
	add := func(label, value string) {
		if value != "" {
			rows = append(rows, [2]string{label, value})
		}
	}
	var errorBlock, note, summary string
	showSummary := false

	switch {
	case isDigest:
		var meta struct {
			Count    int `json:"count"`
			Problems int `json:"problems"`
		}
		_ = json.Unmarshal([]byte(item.PayloadJSON), &meta)
		title = "backup digest"
		switch {
		case meta.Count == 0:
			badge = "no new events"
		case meta.Problems > 0:
			badge = fmt.Sprintf("%d problems", meta.Problems)
			badgeRed = true
		default:
			badge = "all succeeded"
		}
		add("Events", fmt.Sprintf("%d", meta.Count))
		if meta.Count > 0 {
			add("Jobs", fmt.Sprintf("%d", payload.Jobs))
			add("Runs", fmt.Sprintf("%d", payload.Runs))
		}
		if hosts := strings.TrimSpace(payload.Hosts); hosts != "" && show("host") {
			add("Host", hosts)
		}
		if window != "" && show("window") {
			add("Window", window)
		}
		if show("time") {
			add("Sent", timeStr)
		}
		if show("summary") {
			summary = strings.TrimSpace(payload.Message)
			showSummary = summary != ""
		}
	case payload.Test:
		title = fmt.Sprintf("notification test %s", status)
		badge = item.JobName
		if profile := payload.Profile; profile != "" && show("profile") {
			add("Profile", profile)
		}
		if payload.Host != "" && show("host") {
			add("Host", payload.Host)
		}
		if show("time") {
			add("Time", timeStr)
		}
		if community {
			note = "This is a test delivery of the smtp notification backend."
		} else {
			note = "This is a test of the notification backend. No other operations were performed."
		}
	case isRun && !community:
		outcome := "succeeded"
		if item.Type == journal.EventRunFailed {
			outcome = "failed"
			badgeRed = true
		}
		title = fmt.Sprintf("backup %s: %s", outcome, item.JobName)
		badge = outcome
		if show("job") {
			add("Job", item.JobName)
		}
		if item.Engine != "" && show("engine") {
			add("Engine", item.Engine)
		}
		if show("error") && item.Type == journal.EventRunFailed {
			if payload.Message != "" {
				errorBlock = payload.Message
			} else if payload.Category != "" {
				errorBlock = "Error category: " + payload.Category
			}
		}
		if show("failed_task") && payload.FailedTask != "" && item.Type == journal.EventRunFailed {
			failed := payload.FailedTask
			if payload.FailedTasks > 1 {
				failed += fmt.Sprintf(" (+%d more)", payload.FailedTasks-1)
			}
			add("Failed task", failed)
		}
		if show("duration") && payload.Duration != "" {
			add("Duration", payload.Duration)
		}
		if show("size") && payload.SizeBytes > 0 {
			add("Size", FormatBytes(payload.SizeBytes))
		}
		if show("run") && item.RunID != "" {
			add("Run", item.RunID)
		}
		if payload.Host != "" && show("host") {
			add("Host", payload.Host)
		}
		if show("time") {
			add("Time", timeStr)
		}
	default:
		title = fmt.Sprintf("db-backup: %s %s", item.JobName, status)
		if show("run") && item.RunID != "" {
			add("Run", item.RunID)
		}
		if show("task") && item.TaskName != "" {
			add("Task", item.TaskName)
		}
		if show("time") {
			add("Time", timeStr)
		}
		if show("host") && payload.Host != "" {
			add("Host", payload.Host)
		}
		if show("error") {
			if payload.Message != "" {
				errorBlock = payload.Message
			} else if payload.Category != "" {
				errorBlock = "Error category: " + payload.Category
			}
		}
	}

	var body strings.Builder
	body.WriteString(`<div class="wrap">`)
	body.WriteString(`<h1>&gt; ` + html.EscapeString(title) + `</h1>`)
	if badge != "" {
		class := "badge"
		if badgeRed {
			class = "badge bad"
		}
		body.WriteString(`<p><span class="` + class + `">` + html.EscapeString(badge) + `</span></p>`)
	}
	if len(rows) > 0 {
		body.WriteString(`<div class="meta">`)
		for _, row := range rows {
			body.WriteString(`<div><b>` + html.EscapeString(row[0]) + `:</b> ` + html.EscapeString(row[1]) + `</div>`)
		}
		body.WriteString(`</div>`)
	}
	if errorBlock != "" {
		body.WriteString(`<div class="code">` + html.EscapeString(errorBlock) + `</div>`)
	}
	if isDigest && showSummary {
		if jobRows, ok := parseDigestJobRows(summary); ok && len(jobRows) > 0 {
			body.WriteString(`<table>`)
			body.WriteString(`<tr><th>Status</th><th>Job</th><th>Result</th><th>Details</th></tr>`)
			for _, row := range jobRows {
				htmlStatus, badgeClass := "OK", "badge"
				if row.failed {
					htmlStatus, badgeClass = "FAIL", "badge bad"
				}
				body.WriteString(`<tr><td><span class="` + badgeClass + `">` + htmlStatus + `</span></td><td>` + html.EscapeString(row.job) + `</td><td>` + html.EscapeString(row.result) + `</td><td>` + html.EscapeString(row.detail) + `</td></tr>`)
			}
			body.WriteString(`</table>`)
		} else {
			body.WriteString(`<div class="prose">` + ConvertDigestMarkers(MarkdownToHTMLInline(summary)) + `</div>`)
		}
		if showDuration, showSize := show("duration"), show("size"); showDuration || showSize {
			var raw map[string]any
			if json.Unmarshal([]byte(item.PayloadJSON), &raw) != nil {
				raw = nil
			}
			if stats := ParseDigestJobStats(raw); len(stats) > 0 {
				var rows strings.Builder
				for _, stat := range stats {
					dur, size := "", ""
					if showDuration && stat.DurationSecs > 0 {
						dur = FormatDuration(stat.DurationSecs)
					}
					if showSize && stat.SizeBytes > 0 {
						size = FormatBytes(stat.SizeBytes)
					}
					if dur == "" && size == "" {
						continue
					}
					rows.WriteString(`<tr><td>` + html.EscapeString(stat.Job) + `</td>`)
					if showDuration {
						rows.WriteString(`<td>` + html.EscapeString(dur) + `</td>`)
					}
					if showSize {
						rows.WriteString(`<td>` + html.EscapeString(size) + `</td>`)
					}
					rows.WriteString(`</tr>`)
				}
				if rows.Len() > 0 {
					head := `<tr><th>Job</th>`
					if showDuration {
						head += `<th>Time spent</th>`
					}
					if showSize {
						head += `<th>Final size</th>`
					}
					body.WriteString(`<table>` + head + `</tr>` + rows.String() + `</table>`)
				}
			}
		}
	}
	if note != "" {
		body.WriteString(`<p>` + html.EscapeString(note) + `</p>`)
	}
	if trailer := TrailerText(payload.Test); trailer != "" {
		body.WriteString(`<div class="footer">` + html.EscapeString(trailer) + `</div>`)
	}
	if strings.TrimSpace(footer) != "" {
		var raw map[string]any
		_ = json.Unmarshal([]byte(item.PayloadJSON), &raw)
		custom := ExpandPlaceholders(strings.TrimSpace(footer), "html", PlaceholderDataFor(item, raw))
		body.WriteString(`<div class="footer">` + html.EscapeString(custom) + `</div>`)
	}

	body.WriteString(`</div>`)
	document = htmlDocument(title, body.String(), theme)
	return subject, document
}

func htmlDocument(title, inner string, theme SMTPTheme) string {
	pal := theme.Palette
	style := `  body { margin: 0; padding: 0; background: ` + pal.bg + `; color: ` + pal.text + `; font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "Courier New", monospace; -webkit-text-size-adjust: 100%; }
  .wrap { max-width: 560px; width: 100%; margin: 0 auto; padding: 32px 24px; background: ` + pal.bg + `; box-sizing: border-box; }
  h1 { color: ` + pal.title + `; font-size: 22px; margin: 0 0 18px 0; font-weight: 700; letter-spacing: 0.5px; word-break: break-word; overflow-wrap: anywhere; }
  p { color: ` + pal.textDim + `; font-size: 15px; line-height: 1.6; margin: 0 0 14px 0; word-break: break-word; overflow-wrap: anywhere; }
  .meta { background: ` + pal.metaBg + `; border: 1px solid ` + pal.border + `; border-radius: 4px; padding: 12px 16px; margin: 18px 0; font-size: 13px; color: ` + pal.textDim + `; word-break: break-all; overflow-wrap: anywhere; }
  .meta b { color: ` + pal.title + `; font-weight: 600; }
  .code { background: ` + pal.codeBg + `; border: 1px solid ` + pal.border + `; border-radius: 4px; padding: 12px 14px; font-family: ui-monospace, "SF Mono", Menlo, Consolas, monospace; font-size: 12px; line-height: 1.45; color: ` + pal.textDim + `; margin: 0 0 18px 0; white-space: pre-wrap; word-break: break-word; }
  .prose { background: ` + pal.metaBg + `; border: 1px solid ` + pal.border + `; border-radius: 4px; padding: 12px 14px; font-size: 14px; line-height: 1.65; color: ` + pal.text + `; margin: 0 0 18px 0; white-space: pre-wrap; word-break: break-word; }
  .prose b { color: ` + pal.title + `; }
  .prose code { font-family: ui-monospace, "SF Mono", Menlo, Consolas, monospace; font-size: 12px; background: ` + pal.codeBg + `; padding: 1px 5px; border-radius: 3px; }
  .footer { font-size: 12px; color: ` + pal.textDim + `; line-height: 1.7; margin-top: 28px; border-top: 1px solid ` + pal.border + `; padding-top: 12px; }
  .badge { display: inline-block; padding: 2px 8px; background: ` + pal.title + `; color: ` + pal.badgeText + `; font-size: 11px; font-weight: 700; border-radius: 3px; letter-spacing: 1px; text-transform: uppercase; }
  .badge.bad { background: ` + pal.red + `; color: #ffffff; }
  table { border-collapse: collapse; width: 100%; font-size: 13px; margin: 18px 0; }
  th { text-align: left; color: ` + pal.title + `; border: 1px solid ` + pal.border + `; padding: 6px 10px; background: ` + pal.metaBg + `; }
  td { border: 1px solid ` + pal.border + `; padding: 6px 10px; color: ` + pal.textDim + `; vertical-align: top; }`
	if theme.CSS != "" {
		style += "\n" + theme.CSS
	}
	return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>` + html.EscapeString(title) + `</title>
<style>
` + style + `
  @media only screen and (max-width: 1000px) {
    .wrap { padding: 20px 16px !important; }
    h1 { font-size: 19px !important; }
  }
</style>
</head>
<body>
` + inner + `
</body>
</html>`
}

func HTMLWrapText(text string, theme SMTPTheme) string {
	inner := `<div class="wrap"><div class="prose">` + ConvertDigestMarkers(MarkdownToHTMLInline(strings.TrimSpace(text))) + `</div></div>`
	return htmlDocument("db-backup notification", inner, theme)
}

var (
	markdownCode  = regexp.MustCompile("`([^`\n]+)`")
	markdownBold  = regexp.MustCompile(`\*\*(.+?)\*\*`)
	markdownBoldU = regexp.MustCompile(`__([^_\n]+)__`)
)

func MarkdownToHTMLInline(text string) string {
	out := html.EscapeString(text)
	out = markdownCode.ReplaceAllString(out, `<code>$1</code>`)
	out = markdownBold.ReplaceAllString(out, `<b>$1</b>`)
	out = markdownBoldU.ReplaceAllString(out, `<b>$1</b>`)
	return out
}

func ConvertDigestMarkers(html string) string {
	lines := strings.Split(html, "\n")
	for i, line := range lines {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "[OK] "); ok {
			lines[i] = `<span class="badge">OK</span> ` + strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "[OK] "))
			_ = rest
		} else if strings.HasPrefix(strings.TrimSpace(line), "[FAIL] ") {
			rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "[FAIL] "))
			lines[i] = `<span class="badge bad">FAIL</span> ` + rest
		}
	}
	return strings.Join(lines, "\n")
}

func StripMarkdownMarkers(text string) string {
	out := markdownCode.ReplaceAllString(text, "$1")
	out = markdownBold.ReplaceAllString(out, "$1")
	out = markdownBoldU.ReplaceAllString(out, "$1")
	return out
}

type digestJobRow struct {
	job    string
	result string
	detail string
	failed bool
}

func parseDigestJobRows(summary string) ([]digestJobRow, bool) {
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(summary, "\r", "")), "\n")
	var rows []digestJobRow
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(line, "  ") {
			if len(rows) == 0 {
				return nil, false
			}
			text := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "failed: "))
			if rows[len(rows)-1].detail != "" {
				rows[len(rows)-1].detail += "; " + text
			} else {
				rows[len(rows)-1].detail = text
			}
			rows[len(rows)-1].failed = true
			continue
		}
		name, rest, ok := strings.Cut(line, ": ")
		if !ok || name == "" || rest == "" {
			return nil, false
		}
		row := digestJobRow{job: name}
		if i := strings.LastIndex(rest, " ("); i >= 0 && strings.HasSuffix(rest, ")") {
			row.result = strings.TrimSpace(rest[:i]) + " " + rest[i+1:]
		} else {
			row.result = rest
		}
		row.failed = strings.Contains(row.result, "failed")
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, false
	}
	return rows, true
}

func smtpMultipartMessage(cfg *config.SMTPConfig, item journal.Notification, recipients []string, subject, textBody, htmlBody string) []byte {
	from, _ := mail.ParseAddress(cfg.From)
	date, messageID := smtpIdentityHeaders(item, cfg.From)
	boundary := fmt.Sprintf("dbbackup-%d", time.Now().UnixNano())
	format, _ := smtpFormat(cfg)
	headers := ""
	if cfg.DeliveryHeaders {
		themeName := ""
		if t, err := ParseSMTPTheme(cfg.Theme, ""); err == nil {
			themeName = t.Name
		}
		headers = smtpDeliveryHeaders(item, format, themeName)
	}
	message := "From: " + from.Address + "\r\n" +
		"To: " + strings.Join(recipients, ", ") + "\r\n" +
		"Subject: " + cleanSMTPField(subject) + "\r\n" +
		"Date: " + date + "\r\n" +
		"Message-ID: " + messageID + "\r\n" +
		headers +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/alternative; boundary=\"" + boundary + "\"\r\n\r\n" +
		"--" + boundary + "\r\n" +
		"Content-Type: text/plain; charset=UTF-8\r\n\r\n" +
		strings.ReplaceAll(textBody, "\r", "") + "\r\n" +
		"--" + boundary + "\r\n" +
		"Content-Type: text/html; charset=UTF-8\r\n\r\n" +
		strings.ReplaceAll(htmlBody, "\r", "") + "\r\n" +
		"--" + boundary + "--\r\n"
	return []byte(message)
}
