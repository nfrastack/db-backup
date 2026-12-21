// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/license"
	"github.com/nfrastack/db-backup/internal/log"
	"github.com/nfrastack/db-backup/internal/notification"
	sched "github.com/nfrastack/db-backup/internal/scheduler"
	"github.com/nfrastack/db-backup/internal/scheduler/runner"
	versionPkg "github.com/nfrastack/db-backup/internal/version"
)

func cmdScheduler(args []string) int {
	fs := flag.NewFlagSet("scheduler", flag.ExitOnError)
	configFile := fs.String("config", "", "Config file")
	once := fs.Bool("once", false, "Run each job once and exit")
	concurrency := fs.Int("concurrency", 0, "Max simultaneous backup runs (0 = unlimited)")
	fs.Parse(args)

	cfgPaths := globalConfigPaths
	if *configFile != "" {
		cfgPaths = []string{*configFile}
	}

	if len(cfgPaths) == 0 {
		fmt.Fprintf(os.Stderr, "ERROR: no config file found - pass -c /path/to/db-backup.yaml (looked in the working directory and /etc)\n")
		return 1
	}

	cfg, err := config.LoadConfig(cfgPaths...)
	if err != nil {
		log.Error("scheduler", fmt.Sprintf("config: %v", err))
		return 1
	}
	applyDerivedJournalRetention(cfg)

	if *concurrency > 0 {
		cfg.Concurrency = *concurrency
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reportDone := startReportLoop(ctx, cfg)

	log.SetSession(runner.RandomID(3))
	if globalContainer || globalSystemd || !isTerminal(os.Stdout) {
		log.Info("startup", bannerLine(),
			"host", runner.Hostname())
		if note := runtimeNote(); note != "" {
			log.Info("startup", note)
		}
		if buildEdition == "supporter" && runtimeMode() == "supporter" {
			log.Info("startup", "for implementation support and consulting visit: https://nfrastack.com/db-backup")
		}
		log.Info("startup", startupLog())
		if statsMgr != nil {
			statsMgr.LogStartup()
		}
	} else {
		printBanner()
		log.Info("scheduler", startupLog())
		if statsMgr != nil {
			statsMgr.LogStartup()
		}
	}

	logSupporterNudge(len(cfg.Jobs))

	if stale, age := versionPkg.StaleDevBuild(time.Now()); stale {
		log.Warn("startup",
			fmt.Sprintf("dbb develop build is %d days old (built %s) and is likely stale - move to a stable release or rebuild from develop for latest fixes", age, versionPkg.BuildDate),
			"build_date", versionPkg.BuildDate, "age_days", age)
	}

	journalStore, err := journal.OpenConfig(globalJournalConfig)
	if err != nil {
		if errors.Is(err, journal.ErrJournalDisabled) {
			log.Warn("scheduler", "execution journal disabled, continuing without run history")
			journalStore = nil
		} else {
			log.Error("scheduler", "execution journal open failed", "error", err.Error())
			return 1
		}
	}
	if journalStore != nil {
		defer journalStore.Close()

		if !*once {
			profiles := make([]*config.NotificationConfig, 0, len(cfg.Jobs))
			for _, job := range cfg.Jobs {
				if job.NotificationCfg != nil {
					profiles = append(profiles, job.NotificationCfg)
				}
			}
			if err := notification.InitializeDigestDestinations(ctx, globalJournalConfig, profiles); err != nil {
				log.Warn("scheduler", "notification digest initialization failed", "error", err.Error())
			}
			workerDone := make(chan struct{})
			go func() {
				defer close(workerDone)
				notification.Run(ctx, globalJournalConfig, notificationProfileResolver(cfg), 30*time.Second, notificationDestinationResolver(cfg))
			}()
			defer func() {
				cancel()
				select {
				case <-workerDone:
				case <-time.After(15 * time.Second):
					log.Warn("scheduler", "notification worker did not stop before timeout")
				}
			}()
		}
	}

	run := func(job config.JobConfig) error {
		return runner.Run(ctx, job, "scheduled")
	}
	sch := sched.NewWithRunner(cfg, run)
	sch.SetJournal(journalStore)
	sch.SetJournalConfig(globalJournalConfig)
	mode := "daemon"
	if *once {
		mode = "once"
		globalExecutionMode = "once"
	} else {
		globalExecutionMode = "daemon"
	}
	environment := "bare_metal"
	if globalContainer {
		environment = "container"
	} else if globalSystemd {
		environment = "systemd"
	}
	hostname, _ := os.Hostname()
	invocation := journal.Invocation{ExecutionMode: mode, Environment: environment, Hostname: hostname}
	if journalStore != nil {
		invocation.InstanceID = journalStore.InstanceID()
	}
	sch.SetInvocation(invocation)
	if journalStore != nil {
		toolEvent := journal.ToolEvent{
			Type: "startup", ToolVersion: versionPkg.Version, ToolCommit: versionPkg.Commit,
			ToolBuildDate: versionPkg.BuildDate, ToolEdition: license.Edition(), ExecutionMode: invocation.ExecutionMode,
			Environment: invocation.Environment, Hostname: invocation.Hostname, InstanceID: invocation.InstanceID,
		}
		if err := journalStore.RecordStartup(context.Background(), toolEvent); err != nil {
			log.Warn("scheduler", "execution journal startup event failed", "error", err.Error())
		}
		defer func() {
			toolEvent.Type = "shutdown"
			if err := journalStore.AppendToolEvent(context.Background(), toolEvent); err != nil {
				log.Warn("scheduler", "execution journal shutdown event failed", "error", err.Error())
			}
		}()
	}
	if statsTracker != nil {
		sch.SetActivitySink(statsTracker.RecordActivity)
	}
	code := 0
	if *once {
		code = sch.RunOnce()
	} else {
		code = sch.Run()
	}
	if reportDone != nil {
		select {
		case <-reportDone:
		case <-time.After(3 * time.Second):
			log.Warn("scheduler", "usage stats report still submitting - exiting without waiting")
		}
	}
	cancel()
	if code != 0 {
		return code
	}
	return 0
}

func notificationProfileResolver(cfg *config.Config) notification.ProfileResolver {
	return func(jobName string) *config.NotificationConfig {
		for _, job := range cfg.Jobs {
			if job.Name == jobName {
				return job.NotificationCfg
			}
		}
		return nil
	}
}

func notificationDestinationResolver(cfg *config.Config) notification.DestinationResolver {
	return func(channel, destinationKey string) *config.NotificationConfig {
		for _, job := range cfg.Jobs {
			profile := job.NotificationCfg
			if profile == nil {
				continue
			}
			if destination, exists := profile.Destinations[destinationKey]; exists {
				providerType, _ := destination["type"].(string)
				if providerType == channel {
					return profile
				}
			}
		}
		for _, job := range cfg.Jobs {
			profile := job.NotificationCfg
			if profile == nil {
				continue
			}
			if channel == "smtp" && destinationKey == "smtp" && profile.SMTP != nil && len(profile.Digest) > 0 {
				return profile
			}
			if channel == "webhook" && destinationKey == "webhook" && profile.Webhook != nil && len(profile.Digest) > 0 {
				return profile
			}
		}
		return nil
	}
}

func startReportLoop(ctx context.Context, cfg *config.Config) <-chan struct{} {
	if statsMgr == nil || !(statsMgr.Enabled() || statsMgr.VersionCheckEnabled()) {
		return nil
	}
	done := make(chan struct{})
	go func() {
		closed := false
		closeOnce := func() {
			if !closed {
				close(done)
				closed = true
			}
		}
		for first := true; ; first = false {
			if wait := time.Until(statsMgr.NextDue(time.Now())); wait > 0 {
				if first {
					closeOnce()
				}
				select {
				case <-ctx.Done():
					closeOnce()
					return
				case <-time.After(wait):
				}
			}
			statsMgr.TryReport(ctx, statsOpts(), cfg, statsTracker)
			closeOnce()
		}
	}()
	return done
}
