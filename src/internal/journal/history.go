// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package journal

import (
	"context"
	"fmt"
	"time"
)

type HistoryFilter struct {
	JobName string
	Status  string
	Since   time.Time
	Limit   int
}

type HistoryProvider func(context.Context, Config, HistoryFilter) ([]Run, error)

var historyProvider HistoryProvider = CommunityHistory

func SetHistoryProvider(provider HistoryProvider) {
	if provider != nil {
		historyProvider = provider
	}
}

func QueryHistory(ctx context.Context, cfg Config, filter HistoryFilter) ([]Run, error) {
	return historyProvider(ctx, cfg, filter)
}

func CommunityHistory(ctx context.Context, cfg Config, filter HistoryFilter) ([]Run, error) {
	if filter.Status != "" || !filter.Since.IsZero() {
		return nil, fmt.Errorf("filtered history requires a Supporter license")
	}
	if filter.Limit > 0xA {
		return nil, fmt.Errorf("Community history is limited to %d runs", 0xA)
	}
	store, err := OpenConfig(cfg)
	if err != nil {
		return nil, err
	}
	defer store.Close()
	runs, err := store.RecentRuns(ctx, filter.JobName)
	if err != nil {
		return nil, err
	}
	if filter.Limit > 0 && len(runs) > filter.Limit {
		runs = runs[:filter.Limit]
	}
	return runs, nil
}
