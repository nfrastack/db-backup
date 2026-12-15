// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package notification

import (
	"fmt"
	"regexp"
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
