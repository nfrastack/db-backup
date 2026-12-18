// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"context"
	"time"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/license"
	"github.com/nfrastack/db-backup/internal/log"
	"github.com/nfrastack/db-backup/internal/notification"
	"github.com/nfrastack/db-backup/internal/scheduler/runner"
	versionPkg "github.com/nfrastack/db-backup/internal/version"
)

func journalRevision(job config.JobConfig) string {
	job.RunID = ""
	job.Pass = ""
	return journal.Hash(job)
}

func (s *Scheduler) beginJournalRun(ctx context.Context, job config.JobConfig, trigger string) (*journal.Store, string) {
	if s.store == nil {
		return nil, ""
	}
	if job.RunID == "" {
		job.RunID = newRunID()
	}
	log.Debug("scheduler", "creating journal run", "job", job.Name, "trigger", trigger)
	err := s.store.CreateRun(ctx, journal.Run{
		ID:            job.RunID,
		JobName:       job.Name,
		JobRevision:   journalRevision(job),
		Trigger:       trigger,
		Engine:        job.Type,
		QueuedAt:      time.Now().UTC(),
		ToolVersion:   versionPkg.Version,
		ToolCommit:    versionPkg.Commit,
		ToolBuildDate: versionPkg.BuildDate,
		ToolEdition:   license.Edition(),
		ExecutionMode: s.invocation.ExecutionMode,
		Environment:   s.invocation.Environment,
		Hostname:      s.invocation.Hostname,
		InstanceID:    s.invocation.InstanceID,
	})
	if err != nil {
		log.Warn("scheduler", "execution journal run create failed", "job", job.Name, "run_id", job.RunID, "error", err.Error())
		return nil, ""
	}
	return s.store, job.RunID
}

func (s *Scheduler) markJournalRunning(ctx context.Context, store *journal.Store, job config.JobConfig, runID string) {
	if store == nil {
		return
	}
	if err := store.MarkRunning(ctx, runID, time.Now().UTC()); err != nil {
		log.Warn("scheduler", "execution journal run start failed", "run_id", runID, "error", err.Error())
	} else {
		log.Debug("scheduler", "journal run started", "job", job.Name, "run_id", runID)
	}
	startType := notification.OperationEventType(jobNotificationOp(job), "started")
	if err := notification.EmitRun(ctx, s.journalCfg, job, runID, startType, journal.StatusRunning, "", ""); err != nil {
		log.Warn("notifications", "run started event failed", "run_id", runID, "error", err.Error())
	}
}

func (s *Scheduler) finishJournalRun(store *journal.Store, job config.JobConfig, runID, status, category, message, nextRun string) {
	if store == nil {
		return
	}
	if err := store.FinishRun(context.Background(), runID, status, category, message, time.Now().UTC()); err != nil {
		log.Warn("scheduler", "execution journal run finish failed", "run_id", runID, "error", err.Error())
	} else {
		log.Debug("scheduler", "journal run finished", "job", job.Name, "run_id", runID, "status", status)
	}
	eventType := ""
	op := jobNotificationOp(job)
	switch status {
	case journal.StatusSucceeded:
		eventType = notification.OperationEventType(op, "succeeded")
	case journal.StatusFailed:
		eventType = notification.OperationEventType(op, "failed")
	}
	if eventType != "" {
		stats := notification.RunStats{NextRun: nextRun}
		if outcome, ok := runner.TakeOutcome(runID); ok {
			stats.Bytes = outcome.Bytes
			stats.RawBytes = outcome.RawBytes
		}
		if err := notification.EmitRunResult(context.Background(), s.journalCfg, job, runID, eventType, status, category, message, stats); err != nil {
			log.Warn("notifications", "run finished event failed", "run_id", runID, "error", err.Error())
		}
	}
}

func (s *Scheduler) skipJournalRun(ctx context.Context, job config.JobConfig, trigger, reason string) {
	store, runID := s.beginJournalRun(ctx, job, trigger)
	if store == nil {
		return
	}
	if err := store.FinishRun(context.Background(), runID, journal.StatusSkipped, "schedule", reason, time.Now().UTC()); err != nil {
		log.Warn("scheduler", "execution journal run skip failed", "run_id", runID, "error", err.Error())
	} else {
		log.Debug("scheduler", "journal run skipped", "job", job.Name, "run_id", runID, "reason", reason)
	}
}
