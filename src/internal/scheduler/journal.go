// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/license"
	"github.com/nfrastack/db-backup/internal/log"
	versionPkg "github.com/nfrastack/db-backup/internal/version"
)

func journalRevision(job config.JobConfig) string {
	job.RunID = ""
	job.Pass = ""
	data, err := json.Marshal(job)
	if err != nil {
		return job.Name
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (s *Scheduler) beginJournalRun(ctx context.Context, job config.JobConfig, trigger string) (*journal.Store, string) {
	if s.store == nil {
		return nil, ""
	}
	if job.RunID == "" {
		job.RunID = newRunID()
	}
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
	})
	if err != nil {
		log.Warn("scheduler", "execution journal run create failed", "job", job.Name, "run_id", job.RunID, "error", err.Error())
		return nil, ""
	}
	return s.store, job.RunID
}

func (s *Scheduler) markJournalRunning(ctx context.Context, store *journal.Store, runID string) {
	if store == nil {
		return
	}
	if err := store.MarkRunning(ctx, runID, time.Now().UTC()); err != nil {
		log.Warn("scheduler", "execution journal run start failed", "run_id", runID, "error", err.Error())
	}
}

func (s *Scheduler) finishJournalRun(store *journal.Store, runID, status, category string) {
	if store == nil {
		return
	}
	message := ""
	if status == journal.StatusFailed {
		message = "job failed"
	}
	if err := store.FinishRun(context.Background(), runID, status, category, message, time.Now().UTC()); err != nil {
		log.Warn("scheduler", "execution journal run finish failed", "run_id", runID, "error", err.Error())
	}
}

func (s *Scheduler) skipJournalRun(ctx context.Context, job config.JobConfig, trigger, reason string) {
	store, runID := s.beginJournalRun(ctx, job, trigger)
	if store == nil {
		return
	}
	if err := store.FinishRun(context.Background(), runID, journal.StatusSkipped, "schedule", reason, time.Now().UTC()); err != nil {
		log.Warn("scheduler", "execution journal run skip failed", "run_id", runID, "error", err.Error())
	}
}
