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

	"github.com/nfrastack/db-backup/internal/journal"
)

type destinationFilter struct {
	Allow    []string `yaml:"allow"`
	Deny     []string `yaml:"deny"`
	Severity []string `yaml:"severity"`
	Status   []string `yaml:"status"`
}

func destinationEnabled(cfg map[string]any) (bool, error) {
	value, exists := cfg["enabled"]
	if !exists || value == nil {
		return true, nil
	}
	enabled, ok := value.(bool)
	if !ok {
		return false, fmt.Errorf("destination enabled must be a boolean")
	}
	return enabled, nil
}

func decodeDestinationFilter(cfg map[string]any) (destinationFilter, error) {
	value, exists := cfg["events"]
	if !exists || value == nil {
		return destinationFilter{}, nil
	}
	var filter destinationFilter
	switch typed := value.(type) {
	case []string:
		filter.Allow = typed
	case []any:
		items, err := eventStringList(typed)
		if err != nil {
			return destinationFilter{}, err
		}
		filter.Allow = items
	case map[string]any:
		if err := decodeDestination(typed, &filter); err != nil {
			return destinationFilter{}, err
		}
	default:
		return destinationFilter{}, fmt.Errorf("events must be a list or filter object")
	}
	if err := validateDestinationFilter(filter); err != nil {
		return destinationFilter{}, err
	}
	return filter, nil
}

func eventStringList(value []any) ([]string, error) {
	items := make([]string, 0, len(value))
	for _, raw := range value {
		item, ok := raw.(string)
		if !ok || strings.TrimSpace(item) == "" {
			return nil, fmt.Errorf("events must contain non-empty strings")
		}
		items = append(items, item)
	}
	return items, nil
}

func validateDestinationFilter(filter destinationFilter) error {
	for _, eventType := range append(append([]string{}, filter.Allow...), filter.Deny...) {
		if !knownNotificationEvent(eventType) {
			return fmt.Errorf("unknown notification event %q", eventType)
		}
	}
	for _, severity := range filter.Severity {
		switch strings.ToLower(severity) {
		case "info", "warn", "warning", "error", "critical":
		default:
			return fmt.Errorf("unknown notification severity %q", severity)
		}
	}
	for _, status := range filter.Status {
		switch strings.ToLower(status) {
		case "queued", "running", "succeeded", "failed", "skipped", "cancelled", "timed_out", "interrupted":
		default:
			return fmt.Errorf("unknown notification status %q", status)
		}
	}
	return nil
}

func destinationAllows(filter destinationFilter, event journal.NotificationEvent) bool {
	if matches(filter.Deny, event.Type) {
		return false
	}
	if len(filter.Allow) > 0 && !matches(filter.Allow, event.Type) {
		return false
	}
	if len(filter.Severity) > 0 && !matches(filter.Severity, event.Severity) {
		return false
	}
	if len(filter.Status) > 0 && !matches(filter.Status, event.Status) {
		return false
	}
	return true
}

func matches(values []string, value string) bool {
	for _, candidate := range values {
		if strings.EqualFold(strings.TrimSpace(candidate), value) {
			return true
		}
	}
	return false
}

func knownNotificationEvent(eventType string) bool {
	switch eventType {
	case journal.EventRunStarted, journal.EventRunSucceeded, journal.EventRunFailed,
		journal.EventTaskStarted, journal.EventTaskSucceeded, journal.EventTaskFailed,
		journal.EventArtifactCreated, journal.EventArtifactFailed:
		return true
	default:
		return false
	}
}
