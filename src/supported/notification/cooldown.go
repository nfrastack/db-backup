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
	"time"

	"github.com/nfrastack/db-backup/internal/journal"
	core "github.com/nfrastack/db-backup/internal/notification"
)

type cooldownConfig struct {
	Interval string `yaml:"interval"`
}

func decodeCooldown(cfg map[string]any) (cooldownConfig, bool, error) {
	value, exists := cfg["cooldown"]
	if !exists || value == nil {
		return cooldownConfig{}, false, nil
	}
	raw, ok := value.(map[string]any)
	if !ok {
		return cooldownConfig{}, false, fmt.Errorf("cooldown must be an object")
	}
	var cooldown cooldownConfig
	if err := decodeDestination(raw, &cooldown); err != nil {
		return cooldownConfig{}, false, err
	}
	interval, err := time.ParseDuration(cooldown.Interval)
	if err != nil || interval <= 0 {
		return cooldownConfig{}, false, fmt.Errorf("cooldown interval must be a positive duration")
	}
	return cooldown, true, nil
}

func cooldownSuppresses(ctx context.Context, store core.DecisionStore, cfg map[string]any, channel, destinationKey string, event journal.NotificationEvent, now time.Time) (bool, error) {
	cooldown, configured, err := decodeCooldown(cfg)
	if err != nil || !configured {
		return false, err
	}
	interval, _ := time.ParseDuration(cooldown.Interval)
	lastType, _, found, err := store.LastSentNotification(ctx, channel, destinationKey, event.JobName, now.Add(-interval))
	if err != nil || !found {
		return false, err
	}
	if event.Type == journal.EventRunSucceeded && lastType == journal.EventRunFailed {
		return false, nil
	}
	return true, nil
}
