// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package notification

import (
	"encoding/json"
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

const (
	htmlBg     = "#020a02"
	htmlAmber  = "#ffb000"
	htmlGreen  = "#3ddc3d"
	htmlGreen2 = "#5cff5c"
	htmlBorder = "#2ab02a"
	htmlRed    = "#dc2626"
)

func RenderSMTPHTML(fields map[string]bool, footer string, item journal.Notification) (subject, document string) {
	payload := parseSMTPPayload(item)
	status := item.Status
	if status == "" {
		status = item.Type
	}
	community := license.Edition() == "community"
	isDigest := item.Type == journal.EventDigestReady
	isRun := item.Type == journal.EventRunSucceeded || item.Type == journal.EventRunFailed
	subject = smtpSubject(item, payload.Host, status, isDigest)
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
			body.WriteString(`<div class="code">` + MarkdownToHTMLInline(summary) + `</div>`)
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
	document = htmlDocument(title, body.String())
	return subject, document
}

func htmlDocument(title, inner string) string {
	return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>` + html.EscapeString(title) + `</title>
<style>
  body { margin: 0; padding: 0; background: ` + htmlBg + `; color: ` + htmlGreen + `; font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "Courier New", monospace; -webkit-text-size-adjust: 100%; }
  .wrap { max-width: 560px; width: 100%; margin: 0 auto; padding: 32px 24px; background: ` + htmlBg + `; box-sizing: border-box; }
  h1 { color: ` + htmlAmber + `; font-size: 22px; margin: 0 0 18px 0; font-weight: 700; letter-spacing: 0.5px; word-break: break-word; overflow-wrap: anywhere; }
  p { color: ` + htmlGreen2 + `; font-size: 15px; line-height: 1.6; margin: 0 0 14px 0; word-break: break-word; overflow-wrap: anywhere; }
  .meta { background: rgba(13,90,13,0.4); border: 1px solid ` + htmlBorder + `; border-radius: 4px; padding: 12px 16px; margin: 18px 0; font-size: 13px; color: ` + htmlGreen2 + `; word-break: break-all; overflow-wrap: anywhere; }
  .meta b { color: ` + htmlAmber + `; font-weight: 600; }
  .code { background: rgba(13,90,13,0.55); border: 1px solid ` + htmlBorder + `; border-radius: 4px; padding: 12px 14px; font-family: ui-monospace, "SF Mono", Menlo, Consolas, monospace; font-size: 12px; line-height: 1.45; color: ` + htmlGreen2 + `; margin: 0 0 18px 0; white-space: pre-wrap; word-break: break-word; }
  .footer { font-size: 12px; color: ` + htmlGreen2 + `; line-height: 1.7; margin-top: 28px; border-top: 1px solid ` + htmlBorder + `; padding-top: 12px; }
  .badge { display: inline-block; padding: 2px 8px; background: ` + htmlAmber + `; color: ` + htmlBg + `; font-size: 11px; font-weight: 700; border-radius: 3px; letter-spacing: 1px; text-transform: uppercase; }
  .badge.bad { background: ` + htmlRed + `; color: #ffffff; }
  table { border-collapse: collapse; width: 100%; font-size: 13px; margin: 18px 0; }
  th { text-align: left; color: ` + htmlAmber + `; border: 1px solid ` + htmlBorder + `; padding: 6px 10px; background: rgba(13,90,13,0.4); }
  td { border: 1px solid ` + htmlBorder + `; padding: 6px 10px; color: ` + htmlGreen2 + `; vertical-align: top; }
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

func HTMLWrapText(text string) string {
	inner := `<div class="wrap"><div class="code">` + MarkdownToHTMLInline(strings.TrimSpace(text)) + `</div></div>`
	return htmlDocument("db-backup notification", inner)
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
	message := "From: " + from.Address + "\r\n" +
		"To: " + strings.Join(recipients, ", ") + "\r\n" +
		"Subject: " + cleanSMTPField(subject) + "\r\n" +
		"Date: " + date + "\r\n" +
		"Message-ID: " + messageID + "\r\n" +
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
