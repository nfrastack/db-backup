// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package notification

import (
	"context"
	"errors"
	"time"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/log"
)

type ProfileResolver func(jobName string) *config.NotificationConfig

type DestinationResolver func(channel, destinationKey string) *config.NotificationConfig

func Drain(ctx context.Context, journalCfg journal.Config, resolver ProfileResolver, limit int, destinationResolvers ...DestinationResolver) (int, error) {
	if resolver == nil {
		return 0, errors.New("notification profile resolver is required")
	}
	store, err := journal.OpenConfig(journalCfg)
	if err != nil {
		return 0, err
	}
	defer store.Close()
	recovered, err := store.RecoverStaleNotificationsWithPolicy(ctx, time.Now().Add(-5*time.Minute), 10, func(jobName string) (time.Time, int) {
		profile := resolver(jobName)
		if profile == nil {
			return time.Time{}, 10
		}
		maxAttempts, staleAfter, err := deliveryPolicy(profile)
		if err != nil {
			return time.Time{}, 10
		}
		return time.Now().Add(-staleAfter), maxAttempts
	})
	if err != nil {
		return 0, err
	}
	if recovered > 0 {
		log.Warn("notifications", "worker recovered interrupted deliveries", "count", recovered)
	}
	var destinationResolver DestinationResolver
	if len(destinationResolvers) > 0 {
		destinationResolver = destinationResolvers[0]
	}
	if destinationResolver != nil {
		if err := flushDigests(ctx, store, destinationResolver, limit); err != nil {
			return 0, err
		}
	}
	due, err := store.DueNotifications(ctx, time.Now(), limit)
	if err != nil {
		return 0, err
	}
	delivered := 0
	var deliveryErrors []error
	for _, item := range due {
		profile := resolver(item.JobName)
		if profile == nil && destinationResolver != nil {
			profile = destinationResolver(item.Channel, item.DestinationKey)
		}
		if profile == nil {
			continue
		}
		var deliveryErr error
		handled := true
		switch item.Channel {
		case "webhook":
			if profile.Webhook != nil {
				deliveryErr = deliverWebhook(ctx, store, profile, item)
			} else {
				handled = false
			}
		case "smtp":
			if profile.SMTP != nil {
				deliveryErr = deliverSMTP(ctx, store, profile, item)
			} else {
				handled = false
			}
		default:
			deliveryErr = deliverProvider(ctx, store, profile, item)
		}
		if !handled {
			continue
		}
		if deliveryErr != nil {
			deliveryErrors = append(deliveryErrors, deliveryErr)
			continue
		}
		delivered++
	}
	return delivered, errors.Join(deliveryErrors...)
}

func flushDigests(ctx context.Context, store *journal.Store, resolver DestinationResolver, limit int) error {
	batches, err := store.DueDigestBatches(ctx, time.Now(), limit)
	if err != nil {
		return err
	}
	for _, batch := range batches {
		profile := resolver(batch.Channel, batch.DestinationKey)
		if profile == nil {
			continue
		}
		interval, configured, err := configuredDigestInterval(profile.Destinations[batch.DestinationKey])
		if err != nil {
			return err
		}
		if !configured {
			continue
		}
		_, count, err := store.CreateDigestBatch(ctx, batch.Channel, batch.DestinationKey, time.Now().UTC())
		if err != nil {
			return err
		}
		if count > 0 {
			now := time.Now().UTC()
			if err := store.UpdateDigestState(ctx, batch.Channel, batch.DestinationKey, now, now.Add(interval)); err != nil {
				return err
			}
		}
	}
	return nil
}

func configuredDigestInterval(cfg map[string]any) (time.Duration, bool, error) {
	digest, ok := cfg["digest"].(map[string]any)
	if !ok {
		return 0, false, nil
	}
	raw, ok := digest["interval"].(string)
	if !ok || raw == "" {
		return 0, false, errors.New("digest interval is required")
	}
	interval, err := time.ParseDuration(raw)
	if err != nil || interval <= 0 {
		return 0, false, errors.New("digest interval must be a positive duration")
	}
	return interval, true, nil
}

func Run(ctx context.Context, journalCfg journal.Config, resolver ProfileResolver, interval time.Duration, destinationResolvers ...DestinationResolver) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	for {
		if _, err := Drain(ctx, journalCfg, resolver, 100, destinationResolvers...); err != nil && ctx.Err() == nil {
			log.Warn("notifications", "delivery worker pass failed", "error", err.Error())
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return
		case <-timer.C:
		}
	}
}
