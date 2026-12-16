// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package notification

import (
	"encoding/json"
	"fmt"
	"strings"
)

type DigestJobStat struct {
	Job          string
	Runs         int
	DurationSecs int64
	SizeBytes    int64
}

func digestUsageInt(value any) int64 {
	switch typed := value.(type) {
	case int:
		return int64(typed)
	case int64:
		return typed
	case float64:
		return int64(typed)
	case json.Number:
		if n, err := typed.Int64(); err == nil {
			return n
		}
	}
	return 0
}

func ParseDigestJobStats(payload map[string]any) []DigestJobStat {
	raw, ok := payload["job_stats"].([]any)
	if !ok {
		return nil
	}
	stats := make([]DigestJobStat, 0, len(raw))
	for _, entry := range raw {
		row, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		name, _ := row["job"].(string)
		if name == "" {
			continue
		}
		stat := DigestJobStat{
			Job:          name,
			Runs:         int(digestUsageInt(row["runs"])),
			DurationSecs: digestUsageInt(row["duration_secs"]),
			SizeBytes:    digestUsageInt(row["size_bytes"]),
		}
		if stat.Runs == 0 {
			continue
		}
		stats = append(stats, stat)
	}
	if len(stats) == 0 {
		return nil
	}
	return stats
}

func FormatDigestUsage(stats []DigestJobStat, showDuration, showSize bool) string {
	var lines []string
	for _, stat := range stats {
		var parts []string
		if showDuration && stat.DurationSecs > 0 {
			parts = append(parts, "time spent "+FormatDuration(stat.DurationSecs))
		}
		if showSize && stat.SizeBytes > 0 {
			parts = append(parts, "final size "+FormatBytes(stat.SizeBytes))
		}
		if len(parts) == 0 {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s: %s", stat.Job, strings.Join(parts, ", ")))
	}
	return strings.Join(lines, "\n")
}
