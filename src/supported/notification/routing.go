// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
// SPDX-License-Identifier: LicenseRef-NSLv1
//
// This file is part of the Supported (Supporter) edition of db-backup and is
// licensed under the Nfrastack Supporter License v1 (NSLv1).
// It is excluded from the Community build. !community.

//go:build !community

package notification

import (
	"bytes"
	"fmt"
	"sort"
	"strings"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
	"gopkg.in/yaml.v3"
)

type stringList []string

func (s *stringList) UnmarshalYAML(value *yaml.Node) error {
	switch value.Kind {
	case yaml.ScalarNode:
		if strings.TrimSpace(value.Value) == "" {
			return fmt.Errorf("notification list values cannot be empty")
		}
		*s = []string{value.Value}
		return nil
	case yaml.SequenceNode:
		var values []string
		if err := value.Decode(&values); err != nil {
			return err
		}
		*s = values
		return nil
	default:
		return fmt.Errorf("notification value must be a string or list")
	}
}

type routingMatch struct {
	Job      stringList `yaml:"job"`
	Engine   stringList `yaml:"engine"`
	Event    stringList `yaml:"event"`
	Severity stringList `yaml:"severity"`
	Status   stringList `yaml:"status"`
}

type routingRule struct {
	Match routingMatch `yaml:"match"`
	Send  stringList   `yaml:"send"`
	Skip  stringList   `yaml:"skip"`
}

type routingConfig struct {
	Default stringList    `yaml:"default"`
	Rules   []routingRule `yaml:"rules"`
}

func decodeRouting(raw map[string]any) (routingConfig, error) {
	var routing routingConfig
	if len(raw) == 0 {
		return routing, nil
	}
	data, err := yaml.Marshal(raw)
	if err != nil {
		return routing, fmt.Errorf("encode notification routing: %w", err)
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&routing); err != nil {
		return routing, fmt.Errorf("decode notification routing: %w", err)
	}
	return routing, nil
}

func validateRouting(routing routingConfig, destinations map[string]map[string]any) error {
	for _, name := range routing.Default {
		if !destinationExists(destinations, name) {
			return fmt.Errorf("routing default references unknown destination %q", name)
		}
	}
	for _, rule := range routing.Rules {
		if len(rule.Send) == 0 && len(rule.Skip) == 0 {
			return fmt.Errorf("routing rule requires send or skip")
		}
		for _, name := range append(append([]string{}, rule.Send...), rule.Skip...) {
			if !destinationExists(destinations, name) {
				return fmt.Errorf("routing rule references unknown destination %q", name)
			}
		}
		if err := validateRoutingMatch(rule.Match); err != nil {
			return err
		}
	}
	return nil
}

func validateRoutingMatch(match routingMatch) error {
	for _, eventType := range match.Event {
		if !knownNotificationEvent(eventType) {
			return fmt.Errorf("routing match uses unknown event %q", eventType)
		}
	}
	for _, severity := range match.Severity {
		switch strings.ToLower(severity) {
		case "info", "warn", "warning", "error", "critical":
		default:
			return fmt.Errorf("routing match uses unknown severity %q", severity)
		}
	}
	for _, status := range match.Status {
		switch strings.ToLower(status) {
		case "queued", "running", "succeeded", "failed", "skipped", "cancelled", "timed_out", "interrupted":
		default:
			return fmt.Errorf("routing match uses unknown status %q", status)
		}
	}
	return nil
}

func destinationExists(destinations map[string]map[string]any, name string) bool {
	_, exists := destinations[name]
	return exists
}

func selectDestinations(routing routingConfig, destinations map[string]map[string]any, event journal.NotificationEvent) map[string]bool {
	names := make([]string, 0, len(destinations))
	for name := range destinations {
		names = append(names, name)
	}
	sort.Strings(names)
	selected := make(map[string]bool, len(names))
	if len(routing.Default) > 0 {
		for _, name := range routing.Default {
			selected[name] = true
		}
	} else {
		for _, name := range names {
			selected[name] = true
		}
	}
	for _, rule := range routing.Rules {
		if !routingRuleMatches(rule.Match, event) {
			continue
		}
		if len(rule.Send) > 0 {
			selected = make(map[string]bool, len(rule.Send))
			for _, name := range rule.Send {
				selected[name] = true
			}
		}
		for _, name := range rule.Skip {
			delete(selected, name)
		}
		break
	}
	return selected
}

func routingRuleMatches(match routingMatch, event journal.NotificationEvent) bool {
	return matchesStringList(match.Job, event.JobName) &&
		matchesStringList(match.Engine, event.Engine) &&
		matchesStringList(match.Event, event.Type) &&
		matchesStringList(match.Severity, event.Severity) &&
		matchesStringList(match.Status, event.Status)
}

func matchesStringList(values []string, value string) bool {
	return len(values) == 0 || matches(values, value)
}

func routingForProfile(profile *config.NotificationConfig) (routingConfig, error) {
	if profile == nil {
		return routingConfig{}, nil
	}
	return decodeRouting(profile.Routing)
}
