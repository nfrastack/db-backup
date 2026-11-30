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
	recovered, err := store.RecoverStaleNotificationsWithPolicy(ctx, time.Now().Add(-5*time.Minute), 10, func(jobName string) int {
		profile := resolver(jobName)
		if profile == nil {
			return 10
		}
		maxAttempts, _, err := deliveryPolicy(profile)
		if err != nil {
			return 10
		}
		return maxAttempts
	})
	if err != nil {
		return 0, err
	}
	if recovered > 0 {
		log.Warn("notifications", "worker recovered interrupted deliveries", "count", recovered)
	}
	due, err := store.DueNotificationsForChannel(ctx, time.Now(), limit, "webhook")
	if err != nil {
		return 0, err
	}
	delivered := 0
	var deliveryErrors []error
	for _, item := range due {
		if item.Channel != "webhook" {
			continue
		}
		profile := resolver(item.JobName)
		if profile == nil || profile.Webhook == nil {
			continue
		}
		if err := deliverWebhook(ctx, store, profile, item); err != nil {
			deliveryErrors = append(deliveryErrors, err)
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
