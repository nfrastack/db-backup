// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package notification

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/journal"
)

var placeholderPattern = regexp.MustCompile(`%([A-Za-z_][A-Za-z0-9_]*)%`)

var markdownChannels = map[string]bool{
	"ntfy": true, "discord": true, "telegram": true, "slack": true,
	"mattermost": true, "rocketchat": true, "zulip": true,
}

func PlaceholderData(item journal.Notification, payload map[string]any) map[string]string {
	str := func(key string) string {
		value, _ := payload[key].(string)
		return value
	}
	data := map[string]string{
		"jobname":  item.JobName,
		"job":      item.JobName,
		"job_id":   str("job_revision"),
		"hostname": str("host"),
		"host":     str("host"),
		"status":   item.Status,
		"severity": item.Severity,
		"event":    item.Type,
		"run_id":   item.RunID,
		"runid":    item.RunID,
		"task":     item.TaskName,
		"taskname": item.TaskName,
		"task_id":  item.TaskID,
		"engine":   item.Engine,
		"message":  str("message"),
		"trigger":  str("trigger"),
	}
	if duration := str("duration"); duration != "" {
		data["duration"] = duration
		data["elapsed"] = duration
	}
	if size := PayloadSize(payload); size > 0 {
		data["size"] = FormatBytes(size)
		data["size_bytes"] = fmt.Sprintf("%d", size)
	}
	if attempt, ok := payload["attempt"]; ok {
		data["attempt"] = fmt.Sprintf("%v", attempt)
	}
	if !item.OccurredAt.IsZero() {
		data["time"] = item.OccurredAt.Local().Format("2006-01-02 15:04:05 MST")
		data["date"] = item.OccurredAt.Local().Format("2006-01-02")
	}
	for _, key := range []string{"started_at", "finished_at", "next_run"} {
		if raw, ok := payload[key].(string); ok && raw != "" {
			name := strings.TrimSuffix(key, "_at")
			if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
				data[name] = parsed.Local().Format("2006-01-02 15:04 MST")
			} else {
				data[name] = raw
			}
		}
	}
	return data
}

func PlaceholderDataFor(item journal.Notification, payload map[string]any) map[string]string {
	if item.Type == journal.EventDigestReady {
		return DigestPlaceholderData(item, payload)
	}
	return PlaceholderData(item, payload)
}

func DigestPlaceholderData(item journal.Notification, payload map[string]any) map[string]string {
	data := PlaceholderData(item, payload)
	stats := ParseDigestJobStats(payload)
	names := make([]string, 0, len(stats))
	var total int64
	for _, stat := range stats {
		names = append(names, stat.Job)
		total += stat.SizeBytes
	}
	overlayDigestPlaceholders(data, names, total,
		digestUsageInt(payload["count"]), digestUsageInt(payload["problems"]),
		digestUsageInt(payload["runs"]))
	if jobs, ok := payload["jobs"]; ok {
		data["jobs"] = strconv.FormatInt(digestUsageInt(jobs), 10)
	}
	return data
}

func overlayDigestPlaceholders(data map[string]string, jobs []string, sizeBytes, count, problems, runs int64) {
	if len(jobs) > 0 {
		data["jobname"] = strings.Join(jobs, ", ")
		data["job"] = data["jobname"]
		data["jobs"] = strconv.Itoa(len(jobs))
	}
	data["size"] = FormatBytes(sizeBytes)
	data["size_bytes"] = strconv.FormatInt(sizeBytes, 10)
	data["count"] = strconv.FormatInt(count, 10)
	data["problems"] = strconv.FormatInt(problems, 10)
	if runs > 0 {
		data["runs"] = strconv.FormatInt(runs, 10)
	}
	switch {
	case problems > 0:
		data["status"] = fmt.Sprintf("%d failed", problems)
	case count == 0:
		data["status"] = "no new events"
	default:
		data["status"] = "all succeeded"
	}
}

func MarkdownProvider(provider string, cfg map[string]any) bool {
	switch EffectiveFormat(provider, cfg) {
	case "markdown", "md":
		return true
	case "html":
		return provider == "matrix"
	case "plain":
		return false
	}
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "discord", "slack", "mattermost", "rocketchat", "zulip", "gotify", "apprise", "teams":
		return true
	}
	return false
}

func EffectiveFormat(provider string, cfg map[string]any) string {
	format, _ := cfg["format"].(string)
	if normalized := strings.ToLower(strings.TrimSpace(format)); normalized != "" {
		return normalized
	}
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "matrix":
		return "html"
	case "ntfy":
		return "markdown"
	case "smtp":
		if html, _ := cfg["html"].(bool); html {
			return "html"
		}
		return "plain"
	default:
		return ""
	}
}

func DeliveryTag(item journal.Notification, format, theme string) string {
	parts := []string{"dbb"}
	if item.Channel != "" {
		parts = append(parts, item.Channel)
	}
	if item.EventKey != "" {
		parts = append(parts, item.EventKey)
	}
	detail := strings.TrimSpace(format)
	if strings.EqualFold(detail, "html") {
		detail = "html"
		if strings.TrimSpace(theme) != "" {
			detail += "/" + strings.TrimSpace(theme)
		}
	}
	if detail != "" {
		parts = append(parts, "["+detail+"]")
	}
	return strings.Join(parts, " ")
}

func ExpandPlaceholders(text, channel string, data map[string]string) string {
	if !strings.Contains(text, "%") {
		return text
	}
	return placeholderPattern.ReplaceAllStringFunc(text, func(token string) string {
		key := strings.ToLower(token[1 : len(token)-1])
		switch key {
		case "bold":
			return boldOpen(channel)
		case "unbold", "/bold", "nobold":
			return boldClose(channel)
		case "newline", "br":
			return "\n"
		}
		if data != nil {
			if value, ok := data[key]; ok {
				return value
			}
		}
		return token
	})
}

func boldOpen(channel string) string {
	switch strings.ToLower(channel) {
	case "html":
		return "<b>"
	default:
		if markdownChannels[strings.ToLower(channel)] {
			return "**"
		}
		return ""
	}
}

func boldClose(channel string) string {
	switch strings.ToLower(channel) {
	case "html":
		return "</b>"
	default:
		if markdownChannels[strings.ToLower(channel)] {
			return "**"
		}
		return ""
	}
}
