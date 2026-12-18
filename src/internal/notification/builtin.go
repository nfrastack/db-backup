// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package notification

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/log"
)

var builtinProviders = map[string]bool{"smtp": true, "webhook": true}

func IsBuiltinProvider(name string) bool {
	return builtinProviders[strings.ToLower(strings.TrimSpace(name))]
}

type webhookProvider struct{}

func (webhookProvider) Send(ctx context.Context, cfg map[string]any, item journal.Notification) error {
	var decoded config.WebhookConfig
	if err := decodeBuiltin(cfg, &decoded); err != nil {
		return err
	}
	return SendWebhook(ctx, &decoded, item)
}

func init() {
	RegisterProvider("webhook", webhookProvider{})
}

func decodeBuiltin(cfg map[string]any, destination any) error {
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("encode notification provider config: %w", err)
	}
	if err := yaml.Unmarshal(data, destination); err != nil {
		return fmt.Errorf("decode notification provider config: %w", err)
	}
	return nil
}

func builtinSMTPConfig(cfg map[string]any) (*config.SMTPConfig, error) {
	normalized := make(map[string]any, len(cfg))
	for key, value := range cfg {
		normalized[key] = value
	}
	for _, field := range []string{"to", "bcc"} {
		value, exists := normalized[field]
		if !exists || value == nil {
			continue
		}
		list, err := builtinAddressList(value, field)
		if err != nil {
			return nil, err
		}
		normalized[field] = list
	}
	var decoded config.SMTPConfig
	if err := decodeBuiltin(normalized, &decoded); err != nil {
		return nil, err
	}
	return &decoded, nil
}

func builtinAddressList(value any, field string) ([]string, error) {
	switch typed := value.(type) {
	case string:
		if strings.TrimSpace(typed) == "" {
			return nil, nil
		}
		return []string{typed}, nil
	case []string:
		return typed, nil
	case []any:
		out := make([]string, 0, len(typed))
		for _, entry := range typed {
			address, ok := entry.(string)
			if !ok || strings.TrimSpace(address) == "" {
				return nil, fmt.Errorf("smtp %s must be a list of email addresses", field)
			}
			out = append(out, address)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("smtp %s must be an email address or a list of email addresses", field)
	}
}

func sendBuiltinSMTP(ctx context.Context, cfg map[string]any, item journal.Notification) error {
	decoded, err := builtinSMTPConfig(cfg)
	if err != nil {
		return err
	}
	return SendSMTP(ctx, decoded, item)
}

func builtinDestinations(profile *config.NotificationConfig, event journal.NotificationEvent) []journal.NotificationDestination {
	if profile == nil || len(profile.Destinations) == 0 {
		return nil
	}
	names := make([]string, 0, len(profile.Destinations))
	for name := range profile.Destinations {
		names = append(names, name)
	}
	sort.Strings(names)
	var skipped []string
	destinations := make([]journal.NotificationDestination, 0, len(names))
	for _, name := range names {
		cfg := profile.Destinations[name]
		providerType, _ := cfg["type"].(string)
		providerType = strings.ToLower(strings.TrimSpace(providerType))
		if !IsBuiltinProvider(providerType) {
			skipped = append(skipped, name)
			continue
		}
		if enabled, ok := cfg["enabled"].(bool); ok && !enabled {
			destinations = append(destinations, journal.NotificationDestination{
				Channel: providerType, Key: name, DedupeKey: event.Key + ":" + name,
				Suppressed: true, Reason: "disabled",
			})
			continue
		}
		destinations = append(destinations, journal.NotificationDestination{
			Channel: providerType, Key: name, DedupeKey: event.Key + ":" + name,
		})
	}
	if len(skipped) > 0 {
		log.Warn("notifications", "skipping supporter-only providers, only smtp and webhook are available on community", "destinations", strings.Join(skipped, ", "))
	}
	return destinations
}
