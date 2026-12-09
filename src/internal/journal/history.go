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
	Until   time.Time
	Limit   int
}

type ArtifactFilter struct {
	RunID        string
	JobName      string
	DatabaseName string
	Status       string
	StorageKey   string
	Since        time.Time
	Limit        int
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
	if filter.Status != "" || !filter.Since.IsZero() || !filter.Until.IsZero() {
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

type EventProvider func(context.Context, Config, string, int) ([]Event, error)

var eventProvider EventProvider = func(context.Context, Config, string, int) ([]Event, error) {
	return nil, fmt.Errorf("full event export requires a Supporter license")
}

func SetEventProvider(provider EventProvider) {
	if provider != nil {
		eventProvider = provider
	}
}

func QueryEvents(ctx context.Context, cfg Config, runID string, limit int) ([]Event, error) {
	return eventProvider(ctx, cfg, runID, limit)
}

var FailedEventTypes = []string{StatusFailed, StatusTimedOut, "task_" + StatusFailed, "task_" + StatusTimedOut}

type EventWindowProvider func(context.Context, Config, EventFilter) ([]Event, error)

var eventWindowProvider EventWindowProvider = func(context.Context, Config, EventFilter) ([]Event, error) {
	return nil, fmt.Errorf("full event export requires a Supporter license")
}

func SetEventWindowProvider(provider EventWindowProvider) {
	if provider != nil {
		eventWindowProvider = provider
	}
}

func QueryEventsWindow(ctx context.Context, cfg Config, filter EventFilter) ([]Event, error) {
	return eventWindowProvider(ctx, cfg, filter)
}

type ArtifactHistoryProvider func(context.Context, Config, ArtifactFilter) ([]Artifact, error)

var artifactHistoryProvider ArtifactHistoryProvider = CommunityArtifactHistory

func SetArtifactHistoryProvider(provider ArtifactHistoryProvider) {
	if provider != nil {
		artifactHistoryProvider = provider
	}
}

func QueryArtifacts(ctx context.Context, cfg Config, filter ArtifactFilter) ([]Artifact, error) {
	return artifactHistoryProvider(ctx, cfg, filter)
}

func CommunityArtifactHistory(ctx context.Context, cfg Config, filter ArtifactFilter) ([]Artifact, error) {
	if filter.Status != "" || filter.StorageKey != "" || !filter.Since.IsZero() {
		return nil, fmt.Errorf("filtered artifact history requires a Supporter license")
	}
	if filter.Limit > 0xA {
		return nil, fmt.Errorf("Community artifact history is limited to %d rows", 0xA)
	}
	store, err := OpenConfig(cfg)
	if err != nil {
		return nil, err
	}
	defer store.Close()
	artifacts, err := store.RecentArtifacts(ctx, filter.JobName, filter.DatabaseName, filter.RunID)
	if err != nil {
		return nil, err
	}
	if filter.Limit > 0 && len(artifacts) > filter.Limit {
		artifacts = artifacts[:filter.Limit]
	}
	return artifacts, nil
}
