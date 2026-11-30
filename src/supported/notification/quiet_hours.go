// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
// SPDX-License-Identifier: LicenseRef-NSLv1
//
// This file is part of the Supported (Supporter) edition of db-backup and is
// licensed under the Nfrastack Supporter License v1 (NSLv1).
// It is excluded from the Community build. !community.

//go:build !community

package notification

import (
	"fmt"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/nfrastack/db-backup/internal/journal"
)

type quietHours struct {
	Timezone string     `yaml:"timezone"`
	Start    string     `yaml:"start"`
	End      string     `yaml:"end"`
	Severity stringList `yaml:"severity"`
}

var (
	quietHoursMu    sync.Mutex
	quietHoursCache = make(map[string]*time.Location)
)

func decodeQuietHours(cfg map[string]any) (quietHours, bool, error) {
	value, exists := cfg["quiet_hours"]
	if !exists || value == nil {
		return quietHours{}, false, nil
	}
	raw, ok := value.(map[string]any)
	if !ok {
		return quietHours{}, false, fmt.Errorf("quiet_hours must be an object")
	}
	var hours quietHours
	if err := decodeDestination(raw, &hours); err != nil {
		return quietHours{}, false, err
	}
	if hours.Timezone == "" || hours.Start == "" || hours.End == "" {
		return quietHours{}, false, fmt.Errorf("quiet_hours requires timezone, start, and end")
	}
	start, err := parseClock(hours.Start)
	if err != nil {
		return quietHours{}, false, fmt.Errorf("quiet_hours start: %w", err)
	}
	end, err := parseClock(hours.End)
	if err != nil {
		return quietHours{}, false, fmt.Errorf("quiet_hours end: %w", err)
	}
	if start == end {
		return quietHours{}, false, fmt.Errorf("quiet_hours start and end must differ")
	}
	if _, err := loadQuietLocation(hours.Timezone); err != nil {
		return quietHours{}, false, fmt.Errorf("quiet_hours timezone: %w", err)
	}
	for _, severity := range hours.Severity {
		switch strings.ToLower(severity) {
		case "info", "warn", "warning", "error", "critical":
		default:
			return quietHours{}, false, fmt.Errorf("quiet_hours uses unknown severity %q", severity)
		}
	}
	return hours, true, nil
}

func parseClock(value string) (int, error) {
	parsed, err := time.Parse("15:04", value)
	if err != nil {
		return 0, fmt.Errorf("must use HH:MM")
	}
	return parsed.Hour()*60 + parsed.Minute(), nil
}

func loadQuietLocation(name string) (*time.Location, error) {
	quietHoursMu.Lock()
	defer quietHoursMu.Unlock()
	if location, exists := quietHoursCache[name]; exists {
		return location, nil
	}
	location, err := time.LoadLocation(name)
	if err != nil {
		return nil, err
	}
	quietHoursCache[name] = location
	return location, nil
}

func quietHoursActive(hours quietHours, event journal.NotificationEvent, now time.Time) bool {
	if matches(hours.Severity, event.Severity) {
		return false
	}
	location, err := loadQuietLocation(hours.Timezone)
	if err != nil {
		return false
	}
	start, _ := parseClock(hours.Start)
	end, _ := parseClock(hours.End)
	local := now.In(location)
	minutes := local.Hour()*60 + local.Minute()
	if start < end {
		return minutes >= start && minutes < end
	}
	return minutes >= start || minutes < end
}
