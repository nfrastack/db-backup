// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package stats

import (
	"errors"
	"sort"
	"strconv"
	"strings"

	"github.com/nfrastack/db-backup/internal/config"
)

const (
	maxOptionKeys  = 100
	maxOptionToken = 2048
)

var optionKeyCodes = map[string]string{
	"notifications.provider.webhook":      "w",
	"notifications.provider.smtp":         "s",
	"notifications.provider.generic-http": "0",
	"notifications.provider.gotify":       "1",
	"notifications.provider.discord":      "2",
	"notifications.provider.mattermost":   "3",
	"notifications.provider.telegram":     "4",
	"notifications.provider.teams":        "5",
	"notifications.provider.ntfy":         "6",
	"notifications.provider.rocketchat":   "7",
	"notifications.provider.zulip":        "8",
	"notifications.provider.uptimekuma":   "9",
	"notifications.provider.apprise":      "a",
	"notifications.provider.matrix":      "b",
	"log.events":                          "e",
	"log.progress":                        "p",
	"log.json":                            "j",
	"log.file":                            "f",
}

var optionCodeNames = func() map[string]string {
	names := make(map[string]string, len(optionKeyCodes))
	for key, code := range optionKeyCodes {
		names[code] = key
	}
	return names
}()

func collectOptionCounts(cfg *config.Config, logOptions LogOptions) map[string]int {
	if cfg == nil {
		return nil
	}
	counts := make(map[string]int)
	for _, job := range cfg.Jobs {
		seen := make(map[string]bool)
		add := func(key string, enabled bool) {
			if !enabled || seen[key] {
				return
			}
			if _, known := optionKeyCodes[key]; !known {
				return
			}
			seen[key] = true
			counts[key]++
		}
		notification := job.NotificationCfg
		if notification != nil {
			add("notifications.provider.webhook", notification.Webhook != nil)
			add("notifications.provider.smtp", notification.SMTP != nil)
			for _, destination := range notification.Destinations {
				providerType, _ := destination["type"].(string)
				providerType = strings.ToLower(strings.TrimSpace(providerType))
				add("notifications.provider."+providerType, true)
			}
		}
		events := false
		if job.Log != nil && job.Log.Events != nil {
			events = *job.Log.Events
		} else if cfg.Log != nil && cfg.Log.Events != nil {
			events = *cfg.Log.Events
		}
		progress := false
		if job.Log != nil && job.Log.Progress != nil {
			progress = *job.Log.Progress
		} else if cfg.Log != nil && cfg.Log.Progress != nil {
			progress = *cfg.Log.Progress
		}
		add("log.events", events)
		add("log.progress", progress)
		add("log.json", strings.EqualFold(logOptions.Format, "json"))
		add("log.file", strings.EqualFold(logOptions.Type, "file") || strings.EqualFold(logOptions.Type, "both") || job.LogPath != "")
	}
	return counts
}

func encodeOptionCounts(counts map[string]int) string {
	type optionCount struct {
		code  string
		count int
	}
	values := make([]optionCount, 0, len(counts))
	for key, count := range counts {
		code, known := optionKeyCodes[key]
		if !known || count <= 0 {
			continue
		}
		values = append(values, optionCount{code: code, count: count})
	}
	if len(values) == 0 {
		return ""
	}
	sort.Slice(values, func(i, j int) bool { return values[i].code < values[j].code })
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, value.code+":"+strconv.Itoa(value.count))
	}
	token := strings.Join(parts, ",")
	if len(parts) > maxOptionKeys || len(token) > maxOptionToken {
		return ""
	}
	return token
}

func decodeOptionCounts(value string) (map[string]int, error) {
	if len(value) > maxOptionToken {
		return nil, errors.New("option stats token is too large")
	}
	counts := make(map[string]int)
	for _, entry := range strings.Split(value, ",") {
		if entry == "" {
			continue
		}
		code, rawCount, ok := strings.Cut(entry, ":")
		if !ok {
			continue
		}
		key, known := optionCodeNames[code]
		if !known {
			continue
		}
		count, err := strconv.Atoi(rawCount)
		if err != nil || count < 0 {
			continue
		}
		counts[key] = count
		if len(counts) > maxOptionKeys {
			return nil, errors.New("too many option stats keys")
		}
	}
	return counts, nil
}
