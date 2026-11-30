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
	"time"

	"github.com/nfrastack/db-backup/internal/journal"
)

type digestConfig struct {
	Interval string `yaml:"interval"`
}

func decodeDigest(cfg map[string]any) (digestConfig, time.Duration, bool, error) {
	value, exists := cfg["digest"]
	if !exists || value == nil {
		return digestConfig{}, 0, false, nil
	}
	raw, ok := value.(map[string]any)
	if !ok {
		return digestConfig{}, 0, false, fmt.Errorf("digest must be an object")
	}
	var digest digestConfig
	if err := decodeDestination(raw, &digest); err != nil {
		return digestConfig{}, 0, false, err
	}
	interval, err := time.ParseDuration(digest.Interval)
	if err != nil || interval <= 0 {
		return digestConfig{}, 0, false, fmt.Errorf("digest interval must be a positive duration")
	}
	return digest, interval, true, nil
}

func digestEligible(event journal.NotificationEvent) bool {
	if event.Severity == "critical" {
		return false
	}
	if test, _ := event.Payload["test"].(bool); test {
		return false
	}
	return true
}
