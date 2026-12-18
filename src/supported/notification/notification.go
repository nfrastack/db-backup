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
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/license"
	"github.com/nfrastack/db-backup/internal/log"
	core "github.com/nfrastack/db-backup/internal/notification"
)

func init() {
	config.SupporterValidateNotifications = validateNotifications
	core.SupporterDestinations = supporterDestinations
	core.RegisterProvider("generic-http", genericHTTPProvider{})
	core.RegisterProvider("gotify", gotifyProvider{})
	core.RegisterProvider("matrix", matrixProvider{})
	core.RegisterProvider("discord", discordProvider{})
	core.RegisterProvider("mattermost", mattermostProvider{})
	core.RegisterProvider("telegram", telegramProvider{})
	core.RegisterProvider("teams", teamsProvider{})
	core.RegisterProvider("ntfy", ntfyProvider{})
	core.RegisterProvider("smtp", smtpProvider{})
	core.RegisterProvider("rocketchat", rocketChatProvider{})
	core.RegisterProvider("slack", slackProvider{})
	core.RegisterProvider("zulip", zulipProvider{})
	core.RegisterProvider("uptimekuma", uptimeKumaProvider{})
	core.RegisterProvider("apprise", appriseProvider{})
}

func validateNotifications(profile *config.NotificationConfig) error {
	if profile == nil || len(profile.Destinations) == 0 {
		return nil
	}
	routing, err := routingForProfile(profile)
	if err != nil {
		return err
	}
	if err := validateRouting(routing, profile.Destinations); err != nil {
		return err
	}
	for name, cfg := range profile.Destinations {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("notification destination name is required")
		}
		providerType, err := destinationType(cfg)
		if err != nil {
			return fmt.Errorf("notification destination %q: %w", name, err)
		}
		// Community licenses share the same syntax. Unknown providers load
		// fine; delivery skips supporter-only destinations with a warning.
		if !core.ProviderExists(providerType) && license.Edition() != "community" {
			return fmt.Errorf("notification destination %q: unknown provider %q", name, providerType)
		}
		if _, err := decodeDestinationFilter(cfg); err != nil {
			return fmt.Errorf("notification destination %q: %w", name, err)
		}
		if _, err := destinationEnabled(cfg); err != nil {
			return fmt.Errorf("notification destination %q: %w", name, err)
		}
		if _, _, err := decodeQuietHours(cfg); err != nil {
			return fmt.Errorf("notification destination %q: %w", name, err)
		}
		if _, _, err := decodeDedupe(cfg); err != nil {
			return fmt.Errorf("notification destination %q: %w", name, err)
		}
		if _, _, err := decodeCooldown(cfg); err != nil {
			return fmt.Errorf("notification destination %q: %w", name, err)
		}
		if _, _, err := decodeRateLimit(cfg); err != nil {
			return fmt.Errorf("notification destination %q: %w", name, err)
		}
		if err := validateDestinationFormat(name, providerType, cfg); err != nil {
			return err
		}
		if err := validateDestinationTheme(name, providerType, cfg); err != nil {
			return err
		}
		if _, _, _, err := decodeDigest(cfg); err != nil {
			return fmt.Errorf("notification destination %q: %w", name, err)
		}
		if digest, ok := cfg["digest"].(map[string]any); ok {
			if err := validateDestinationTemplate(digest); err != nil {
				return fmt.Errorf("notification destination %q: %w", name, err)
			}
		}
		if err := validateDestinationTemplate(cfg); err != nil {
			return fmt.Errorf("notification destination %q: %w", name, err)
		}
	}
	return nil
}

var destinationFormats = map[string][]string{
	"matrix": {"html", "plain"},
	"ntfy":   {"markdown", "plain"},
	"smtp":   {"html", "plain"},
}

func validateDestinationFormat(name, providerType string, cfg map[string]any) error {
	raw, ok := cfg["format"]
	if !ok || raw == nil {
		return nil
	}
	if !core.ProviderExists(providerType) {
		return nil
	}
	format, ok := raw.(string)
	if !ok {
		return fmt.Errorf("notification destination %q: format must be a string", name)
	}
	if strings.TrimSpace(format) == "" {
		return nil
	}
	allowed, supported := destinationFormats[providerType]
	if !supported {
		return fmt.Errorf("notification destination %q: format is not supported for provider %q", name, providerType)
	}
	normalized := strings.ToLower(strings.TrimSpace(format))
	for _, allow := range allowed {
		if normalized == allow {
			return nil
		}
	}
	return fmt.Errorf("notification destination %q: invalid format %q for provider %q (want %s)", name, format, providerType, strings.Join(allowed, " or "))
}

func validateDestinationTheme(name, providerType string, cfg map[string]any) error {
	raw, ok := cfg["theme"]
	if !ok || raw == nil {
		return nil
	}
	if !core.ProviderExists(providerType) {
		return nil
	}
	theme, ok := raw.(string)
	if !ok {
		return fmt.Errorf("notification destination %q: theme must be a string", name)
	}
	if strings.TrimSpace(theme) == "" {
		return nil
	}
	if providerType != "smtp" {
		return fmt.Errorf("notification destination %q: theme is not supported for provider %q", name, providerType)
	}
	normalized := strings.ToLower(strings.TrimSpace(theme))
	if normalized == "" || normalized == "default" {
		normalized = "retro"
	}
	if normalized != "retro" && normalized != "clean" && normalized != "modern" && normalized != "custom" {
		return fmt.Errorf("notification destination %q: invalid theme %q for provider %q (want retro, clean, modern or custom)", name, theme, providerType)
	}
	return nil
}

var communityLicenseWarned = struct {
	mu   sync.Mutex
	seen map[string]bool
}{seen: map[string]bool{}}

func warnCommunityLicenseOnce(profile *config.NotificationConfig) {
	name := "(unnamed)"
	if profile != nil && profile.ProfileName != "" {
		name = profile.ProfileName
	}
	communityLicenseWarned.mu.Lock()
	defer communityLicenseWarned.mu.Unlock()
	if communityLicenseWarned.seen[name] {
		return
	}
	communityLicenseWarned.seen[name] = true
	log.Warn("notifications", "skipping supporter-only providers: only smtp and webhook are available without a Supporter license", "profile", name)
}

var supporterOnlyDestinationOptions = []string{
	"events", "fields", "subject", "template", "digest",
	"quiet_hours", "dedupe", "cooldown", "rate_limit",
}

var communityOptionsWarned = struct {
	mu   sync.Mutex
	seen map[string]bool
}{seen: map[string]bool{}}

func warnCommunityOptionsOnce(profile *config.NotificationConfig, ignored map[string]bool) {
	if len(ignored) == 0 {
		return
	}
	name := "(unnamed)"
	if profile != nil && profile.ProfileName != "" {
		name = profile.ProfileName
	}
	options := make([]string, 0, len(ignored))
	for option := range ignored {
		options = append(options, option)
	}
	sort.Strings(options)
	communityOptionsWarned.mu.Lock()
	defer communityOptionsWarned.mu.Unlock()
	if communityOptionsWarned.seen[name] {
		return
	}
	communityOptionsWarned.seen[name] = true
	log.Warn("notifications", "community ignores supporter-only destination options and delivers standard messages immediately", "profile", name, "options", strings.Join(options, ", "))
}

func supporterDestinations(ctx context.Context, profile *config.NotificationConfig, event journal.NotificationEvent, store core.DecisionStore) ([]journal.NotificationDestination, error) {
	if profile == nil || len(profile.Destinations) == 0 {
		return nil, nil
	}
	licenseErr := license.AllowNotifications()
	routing, err := routingForProfile(profile)
	if err != nil {
		return nil, err
	}
	selected := selectDestinations(routing, profile.Destinations, event)
	names := make([]string, 0, len(profile.Destinations))
	for name := range profile.Destinations {
		names = append(names, name)
	}
	sort.Strings(names)
	destinations := make([]journal.NotificationDestination, 0, len(names))
	ignoredOptions := map[string]bool{}
	if licenseErr != nil && len(profile.Routing) > 0 {
		ignoredOptions["routing"] = true
	}
	for _, name := range names {
		if licenseErr != nil {
			providerType, _ := profile.Destinations[name]["type"].(string)
			if !core.IsBuiltinProvider(providerType) {
				warnCommunityLicenseOnce(profile)
				destinations = append(destinations, journal.NotificationDestination{
					Channel: providerType, Key: name, DedupeKey: event.Key + ":" + name,
					Suppressed: true, Reason: "license",
				})
				continue
			}
			enabled, err := destinationEnabled(profile.Destinations[name])
			if err != nil {
				return nil, fmt.Errorf("notification destination %q: %w", name, err)
			}
			if !enabled {
				destinations = append(destinations, journal.NotificationDestination{
					Channel: providerType, Key: name, DedupeKey: event.Key + ":" + name,
					Suppressed: true, Reason: "disabled",
				})
				continue
			}
			for _, option := range supporterOnlyDestinationOptions {
				if value, ok := profile.Destinations[name][option]; ok && value != nil {
					ignoredOptions[option] = true
				}
			}
			destinations = append(destinations, journal.NotificationDestination{
				Channel: providerType, Key: name, DedupeKey: event.Key + ":" + name,
			})
			continue
		}
		if !selected[name] {
			providerType, _ := profile.Destinations[name]["type"].(string)
			destinations = append(destinations, journal.NotificationDestination{
				Channel: providerType, Key: name, DedupeKey: event.Key + ":" + name,
				Suppressed: true, Reason: "routing",
			})
			continue
		}
		providerType, err := destinationType(profile.Destinations[name])
		if err != nil {
			return nil, fmt.Errorf("notification destination %q: %w", name, err)
		}
		enabled, err := destinationEnabled(profile.Destinations[name])
		if err != nil {
			return nil, fmt.Errorf("notification destination %q: %w", name, err)
		}
		if !enabled {
			destinations = append(destinations, journal.NotificationDestination{
				Channel: providerType, Key: name, DedupeKey: event.Key + ":" + name,
				Suppressed: true, Reason: "disabled",
			})
			continue
		}
		if !core.ProviderExists(providerType) {
			return nil, fmt.Errorf("notification destination %q: unknown provider %q", name, providerType)
		}
		if licenseErr != nil && !core.IsBuiltinProvider(providerType) {
			warnCommunityLicenseOnce(profile)
			destinations = append(destinations, journal.NotificationDestination{
				Channel: providerType, Key: name, DedupeKey: event.Key + ":" + name,
				Suppressed: true, Reason: "license",
			})
			continue
		}
		filter, err := decodeDestinationFilter(profile.Destinations[name])
		if err != nil {
			return nil, fmt.Errorf("notification destination %q: %w", name, err)
		}
		if !destinationAllows(filter, event) {
			destinations = append(destinations, journal.NotificationDestination{
				Channel: providerType, Key: name, DedupeKey: event.Key + ":" + name,
				Suppressed: true, Reason: "destination_filter",
			})
			continue
		}
		hours, configured, err := decodeQuietHours(profile.Destinations[name])
		if err != nil {
			return nil, fmt.Errorf("notification destination %q: %w", name, err)
		}
		if configured && quietHoursActive(hours, event, time.Now().UTC()) {
			destinations = append(destinations, journal.NotificationDestination{
				Channel: providerType, Key: name, DedupeKey: event.Key + ":" + name,
				Suppressed: true, Reason: "quiet_hours",
			})
			continue
		}
		suppressed, err := dedupeSuppresses(ctx, store, profile.Destinations[name], providerType, name, event, time.Now().UTC())
		if err != nil {
			return nil, fmt.Errorf("notification destination %q: %w", name, err)
		}
		if suppressed {
			destinations = append(destinations, journal.NotificationDestination{
				Channel: providerType, Key: name, DedupeKey: event.Key + ":" + name,
				Suppressed: true, Reason: "dedupe",
			})
			continue
		}
		suppressed, err = cooldownSuppresses(ctx, store, profile.Destinations[name], providerType, name, event, time.Now().UTC())
		if err != nil {
			return nil, fmt.Errorf("notification destination %q: %w", name, err)
		}
		if suppressed {
			destinations = append(destinations, journal.NotificationDestination{
				Channel: providerType, Key: name, DedupeKey: event.Key + ":" + name,
				Suppressed: true, Reason: "cooldown",
			})
			continue
		}
		suppressed, err = rateLimitSuppresses(ctx, store, profile.Destinations[name], providerType, name, event, time.Now().UTC())
		if err != nil {
			return nil, fmt.Errorf("notification destination %q: %w", name, err)
		}
		if suppressed {
			destinations = append(destinations, journal.NotificationDestination{
				Channel: providerType, Key: name, DedupeKey: event.Key + ":" + name,
				Suppressed: true, Reason: "rate_limit",
			})
			continue
		}
		_, interval, digestConfigured, err := decodeDigest(profile.Destinations[name])
		if err != nil {
			return nil, fmt.Errorf("notification destination %q: %w", name, err)
		}
		if digestConfigured && digestEligible(event) {
			now := time.Now().UTC()
			if err := store.EnsureDigestState(ctx, providerType, name, now.Add(interval)); err != nil {
				return nil, fmt.Errorf("notification destination %q: %w", name, err)
			}
			destinations = append(destinations, journal.NotificationDestination{
				Channel: providerType, Key: name, DedupeKey: event.Key + ":" + name, Digest: true,
			})
			continue
		}
		destinations = append(destinations, journal.NotificationDestination{
			Channel: providerType, Key: name, DedupeKey: event.Key + ":" + name,
		})
	}
	if licenseErr != nil {
		warnCommunityOptionsOnce(profile, ignoredOptions)
	}
	return destinations, nil
}

func destinationType(cfg map[string]any) (string, error) {
	value, ok := cfg["type"].(string)
	if !ok || strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("provider type is required")
	}
	return strings.ToLower(strings.TrimSpace(value)), nil
}
