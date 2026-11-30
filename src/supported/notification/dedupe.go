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

type dedupeConfig struct {
	Interval string     `yaml:"interval"`
	Key      stringList `yaml:"key"`
}

func decodeDedupe(cfg map[string]any) (dedupeConfig, bool, error) {
	value, exists := cfg["dedupe"]
	if !exists || value == nil {
		return dedupeConfig{}, false, nil
	}
	raw, ok := value.(map[string]any)
	if !ok {
		return dedupeConfig{}, false, fmt.Errorf("dedupe must be an object")
	}
	var dedupe dedupeConfig
	if err := decodeDestination(raw, &dedupe); err != nil {
		return dedupeConfig{}, false, err
	}
	interval, err := time.ParseDuration(dedupe.Interval)
	if err != nil || interval <= 0 {
		return dedupeConfig{}, false, fmt.Errorf("dedupe interval must be a positive duration")
	}
	if len(dedupe.Key) == 0 {
		dedupe.Key = stringList{"job", "event"}
	}
	for _, key := range dedupe.Key {
		switch strings.ToLower(key) {
		case "job", "event":
		default:
			return dedupeConfig{}, false, fmt.Errorf("dedupe key %q is not supported", key)
		}
	}
	return dedupe, true, nil
}

func dedupeSuppresses(ctx context.Context, store core.DecisionStore, cfg map[string]any, channel, destinationKey string, event journal.NotificationEvent, now time.Time) (bool, error) {
	dedupe, configured, err := decodeDedupe(cfg)
	if err != nil || !configured {
		return false, err
	}
	interval, _ := time.ParseDuration(dedupe.Interval)
	jobName := ""
	eventType := ""
	if matches(dedupe.Key, "job") {
		jobName = event.JobName
	}
	if matches(dedupe.Key, "event") {
		eventType = event.Type
	}
	return store.HasSentNotification(ctx, channel, destinationKey, jobName, eventType, now.Add(-interval))
}
