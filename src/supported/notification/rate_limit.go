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
	"fmt"
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/journal"
	core "github.com/nfrastack/db-backup/internal/notification"
)

type rateLimitConfig struct {
	Burst    int        `yaml:"burst"`
	Interval string     `yaml:"interval"`
	Severity stringList `yaml:"severity"`
}

func decodeRateLimit(cfg map[string]any) (rateLimitConfig, bool, error) {
	value, exists := cfg["rate_limit"]
	if !exists || value == nil {
		return rateLimitConfig{}, false, nil
	}
	raw, ok := value.(map[string]any)
	if !ok {
		return rateLimitConfig{}, false, fmt.Errorf("rate_limit must be an object")
	}
	var limit rateLimitConfig
	if err := decodeDestination(raw, &limit); err != nil {
		return rateLimitConfig{}, false, err
	}
	if limit.Burst < 1 {
		return rateLimitConfig{}, false, fmt.Errorf("rate_limit burst must be positive")
	}
	interval, err := time.ParseDuration(limit.Interval)
	if err != nil || interval <= 0 {
		return rateLimitConfig{}, false, fmt.Errorf("rate_limit interval must be a positive duration")
	}
	for _, severity := range limit.Severity {
		switch strings.ToLower(severity) {
		case "info", "warn", "warning", "error", "critical":
		default:
			return rateLimitConfig{}, false, fmt.Errorf("rate_limit uses unknown severity %q", severity)
		}
	}
	return limit, true, nil
}

func rateLimitSuppresses(ctx context.Context, store core.DecisionStore, cfg map[string]any, channel, destinationKey string, event journal.NotificationEvent, now time.Time) (bool, error) {
	limit, configured, err := decodeRateLimit(cfg)
	if err != nil || !configured {
		return false, err
	}
	if matches(limit.Severity, event.Severity) {
		return false, nil
	}
	interval, _ := time.ParseDuration(limit.Interval)
	count, err := store.CountSentNotifications(ctx, channel, destinationKey, now.Add(-interval))
	if err != nil {
		return false, err
	}
	return count >= limit.Burst, nil
}
