// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"os"
	"strconv"
	"time"

	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/license"
	"github.com/nfrastack/db-backup/internal/log"
	"github.com/nfrastack/db-backup/internal/scheduler/runner"
	versionPkg "github.com/nfrastack/db-backup/internal/version"
)

func recordManualRun(op string, start time.Time, code int) string {
	store, err := journal.OpenConfig(globalJournalConfig)
	if err != nil {
		if !errors.Is(err, journal.ErrJournalDisabled) {
			log.Warn("journal", "execution journal open failed", "error", err.Error())
		}
		return ""
	}
	defer store.Close()
	engine := manualOpDetail.engine
	if engine == "" {
		engine = op
	}
	runID := runner.RandomID(4)
	hostname, _ := os.Hostname()
	environment := "bare_metal"
	if globalContainer {
		environment = "container"
	} else if globalSystemd {
		environment = "systemd"
	}
	mode := globalExecutionMode
	if mode == "" {
		mode = "foreground"
	}
	run := journal.Run{
		ID: runID, JobName: op, JobRevision: journal.Hash(map[string]string{"operation": op}),
		Trigger: "manual", Engine: engine, QueuedAt: start.UTC(), ToolVersion: versionPkg.Version,
		ToolCommit: versionPkg.Commit, ToolBuildDate: versionPkg.BuildDate, ToolEdition: license.Edition(),
		ExecutionMode: mode, Environment: environment, Hostname: hostname, InstanceID: store.InstanceID(),
	}
	ctx := context.Background()
	if err := store.CreateRun(ctx, run); err != nil {
		log.Warn("journal", "execution journal run create failed", "error", err.Error())
		return ""
	}
	if err := store.MarkRunning(ctx, runID, start.UTC()); err != nil {
		log.Warn("journal", "execution journal run start failed", "error", err.Error())
	}
	status := journal.StatusSucceeded
	message := ""
	if code != 0 {
		status = journal.StatusFailed
		message = "exit status " + strconv.Itoa(code)
	}
	if err := store.FinishRun(ctx, runID, status, op, message, time.Now().UTC()); err != nil {
		log.Warn("journal", "execution journal run finish failed", "error", err.Error())
	}
	return runID
}
