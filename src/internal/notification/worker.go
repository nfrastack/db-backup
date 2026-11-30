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

func Drain(ctx context.Context, journalCfg journal.Config, resolver ProfileResolver, limit int) (int, error) {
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
	due, err := store.DueNotifications(ctx, time.Now(), limit)
	if err != nil {
		return 0, err
	}
	delivered := 0
	var deliveryErrors []error
	for _, item := range due {
		profile := resolver(item.JobName)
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

func Run(ctx context.Context, journalCfg journal.Config, resolver ProfileResolver, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	for {
		if _, err := Drain(ctx, journalCfg, resolver, 100); err != nil && ctx.Err() == nil {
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
