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
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/database"
	"github.com/nfrastack/db-backup/internal/database/objects"
	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/license"
	"github.com/nfrastack/db-backup/internal/log"
	"github.com/nfrastack/db-backup/internal/notification"
	"github.com/nfrastack/db-backup/internal/scheduler/runner"
	versionPkg "github.com/nfrastack/db-backup/internal/version"
)

type objectFlag objects.Objects

func (f *objectFlag) String() string {
	return ""
}

func (f *objectFlag) Set(s string) error {
	k, v, ok := strings.Cut(s, "=")
	k = strings.TrimSpace(k)
	if !ok || k == "" {
		return fmt.Errorf("--object must be key=value (got %q)", s)
	}
	var b bool
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true":
		b = true
	case "false":
		b = false
	default:
		return fmt.Errorf("--object %q must be true or false (got %q)", k, v)
	}
	if *f == nil {
		*f = objectFlag{}
	}
	bb := b
	(*f)[k] = &bb
	return nil
}

type optionFlag map[string]string

func (f *optionFlag) String() string {
	return ""
}

func (f *optionFlag) Set(s string) error {
	k, v, ok := strings.Cut(s, "=")
	k = strings.TrimSpace(k)
	if !ok || k == "" {
		return fmt.Errorf("--option must be key=value (got %q)", s)
	}
	if *f == nil {
		*f = optionFlag{}
	}
	(*f)[k] = v
	return nil
}

func runManualDump(ctx context.Context, job config.JobConfig) error {
	if job.RunID == "" {
		job.RunID = runner.RandomID(4)
	}
	if job.Name == "" {
		job.Name = "manual-" + job.Type
	}
	store, err := journal.OpenConfig(globalJournalConfig)
	if err != nil {
		if !errors.Is(err, journal.ErrJournalDisabled) {
			log.Warn("backup", "execution journal open failed", "error", err.Error())
		}
		return runner.Run(ctx, job, "manual")
	}
	defer store.Close()
	revisionJob := job
	revisionJob.RunID = ""
	revisionJob.Pass = ""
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
		ID: job.RunID, JobName: job.Name, JobRevision: journal.Hash(revisionJob), Trigger: "manual",
		Engine: job.Type, QueuedAt: time.Now().UTC(), ToolVersion: versionPkg.Version,
		ToolCommit: versionPkg.Commit, ToolBuildDate: versionPkg.BuildDate, ToolEdition: license.Edition(),
		ExecutionMode: mode, Environment: environment, Hostname: hostname, InstanceID: store.InstanceID(),
	}
	if err := store.CreateRun(ctx, run); err != nil {
		log.Warn("backup", "execution journal run create failed", "error", err.Error())
		return runner.Run(ctx, job, "manual")
	}
	if err := store.MarkRunning(ctx, run.ID, time.Now().UTC()); err != nil {
		log.Warn("backup", "execution journal run start failed", "error", err.Error())
	}
	if err := notification.EmitRun(ctx, globalJournalConfig, job, run.ID, journal.EventRunStarted, journal.StatusRunning, "", ""); err != nil {
		log.Warn("notifications", "run started event failed", "run_id", run.ID, "error", err.Error())
	}
	runner.CacheOutcomeSink()
	runErr := runner.Run(ctx, job, "manual")
	status := journal.StatusSucceeded
	category := ""
	message := ""
	if runErr != nil {
		status = journal.StatusFailed
		category = "backup"
		message = runErr.Error()
	}
	if ctx.Err() != nil {
		status = journal.StatusCancelled
		category = "manual"
	}
	if err := store.FinishRun(context.Background(), run.ID, status, category, message, time.Now().UTC()); err != nil {
		log.Warn("backup", "execution journal run finish failed", "error", err.Error())
	}
	notificationType := ""
	switch status {
	case journal.StatusSucceeded:
		notificationType = journal.EventRunSucceeded
	case journal.StatusFailed:
		notificationType = journal.EventRunFailed
	}
	if notificationType != "" {
		stats := notification.RunStats{}
		if outcome, ok := runner.TakeOutcome(run.ID); ok {
			stats.Bytes = outcome.Bytes
			stats.RawBytes = outcome.RawBytes
		}
		if err := notification.EmitRunResult(context.Background(), globalJournalConfig, job, run.ID, notificationType, status, category, message, stats); err != nil {
			log.Warn("notifications", "run finished event failed", "run_id", run.ID, "error", err.Error())
		}
	}
	return runErr
}

func cmdDump(args []string) int {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	fs := flag.NewFlagSet("dump", flag.ExitOnError)
	dbType := fs.String("type", "", "Database type ("+database.TypeList()+")")
	dbHost := fs.String("host", "localhost", "Database host")
	dbPort := fs.Int("port", 0, "Database port")
	dbUser := fs.String("user", "", "Database user")
	dbPass := fs.String("pass", "", "Database password (or file:///path or env://VAR)")
	dbName := fs.String("name", "", "Database name(s), comma separated, or ALL")
	dbExclude := fs.String("exclude", "", "Databases to skip when --name ALL (comma-separated, glob supported)")
	dbVersion := fs.Int("version", 0, "Engine version (influx: 1|2; 0 = auto detect)")
	authSource := fs.String("auth-source", "", "Authentication/connect database (mongo authSource, postgres connect DB for ALL/globals)")
	compressType := fs.String("compress", "zstd", "Compression (none|gz|bz|xz|zstd)")
	compressLevel := fs.Int("level", 3, "Compression level")
	checksumType := fs.String("checksum", "md5", "Checksum (md5|sha1|none)")
	storagePath := fs.String("storage-path", config.StoragePath(), "Storage path/prefix (filesystem)")
	storageProfile := fs.String("storage-profile", "", "Storage profile (resolved from -c <config>)")
	strategy := fs.String("strategy", "full", "Backup strategy (full|incremental|differential)")
	splitDB := fs.Bool("split-db", true, "Backup each database into its own file")
	globalsOnly := fs.Bool("globals", false, "Backup only global objects (PostgreSQL roles, grants)")
	var objectFlags objectFlag
	var optionFlags optionFlag
	fs.Var(&objectFlags, "object", "Object inclusion toggle key=false (repeatable, e.g. --object views=false)")
	fs.Var(&optionFlags, "option", "Object option key=value (repeatable, e.g. --option blob_format=raw)")
	tablesInclude := fs.String("tables-include", "", "Only these tables/collections (comma separated, glob supported)")
	tablesExclude := fs.String("tables-exclude", "", "Skip these tables/collections (comma separated, glob supported)")
	tablesSchemaOnly := fs.String("tables-schema-only", "", "Dump structure only for these tables (comma separated, * = all)")
	schemaOnly := fs.Bool("schema-only", false, "Dump structure only, no data")
	encryptionType := fs.String("encryption", "", "Encryption type (age|pgp|openpgp|gpg|openssl)")
	ageRecipient := fs.String("age-recipient", "", "Age recipient (public key, comma separated for multiple)")
	agePass := fs.String("age-passphrase", "", "Age passphrase (symmetric encryption)")
	gpgRecipient := fs.String("gpg-recipient", "", "GPG recipient (public key file path or armored key, comma separated for multiple)")
	gpgPass := fs.String("gpg-passphrase", "", "OpenPGP/GPG passphrase (symmetric encryption)")
	opensslPass := fs.String("openssl-passphrase", "", "OpenSSL passphrase (AES-256-CBC pbkdf2)")
	fs.Parse(args)

	log.Info("startup", bannerLine(),
		"host", runner.Hostname())

	if len(fs.Args()) > 0 && *dbType == "" && len(globalConfigPaths) == 0 {
		fmt.Fprintf(os.Stderr, "ERROR: job '%s' requires a config file\n", fs.Arg(0))
		fmt.Fprintf(os.Stderr, "  use -c <config.yml> dump <jobname>\n")
		fmt.Fprintf(os.Stderr, "  or run flat mode:\n")
		fmt.Fprintf(os.Stderr, "    dbb dump --type <dbtype> --host <host> --user <user> --pass <pass> --name <db> [--storage-path <dir>]\n")
		return 1
	}

	if *dbType == "" && len(globalConfigPaths) > 0 {
		cfg, err := config.LoadConfig(globalConfigPaths...)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: config: %v\n", err)
			return 1
		}
		applyDerivedJournalRetention(cfg)

		if len(fs.Args()) > 0 {
			jobName := fs.Arg(0)
			for _, job := range cfg.Jobs {
				if job.Name != jobName {
					continue
				}
				if globalProgress != nil {
					job.Progress = globalProgress
				}
				if err := runManualDump(ctx, job); err != nil {
					return 1
				}
				return 0
			}
			fmt.Fprintf(os.Stderr, "ERROR: job '%s' not found in config\n", jobName)
			fmt.Fprintf(os.Stderr, "Available jobs:\n")
			for _, j := range cfg.Jobs {
				fmt.Fprintf(os.Stderr, "  %s (type: %s, host: %s)\n", j.Name, j.Type, j.Host)
			}
			return 1
		}

		fmt.Fprintf(os.Stderr, "ERROR: no job name specified\n")
		fmt.Fprintf(os.Stderr, "Usage: dbb -config %s dump <jobname>\n", globalConfigPath)
		fmt.Fprintf(os.Stderr, "Available jobs:\n")
		for _, j := range cfg.Jobs {
			fmt.Fprintf(os.Stderr, "  %s (type: %s, host: %s)\n", j.Name, j.Type, j.Host)
		}
		return 1
	}

	if *dbType == "" {
		fmt.Fprintf(os.Stderr, "ERROR: --type is required (%s)\n", database.TypeList())
		fmt.Fprintf(os.Stderr, "  run: dbb dump --type <dbtype> --host <host> --user <user> --pass <pass> --name <db> [--storage-path <dir>]\n")
		fmt.Fprintf(os.Stderr, "  or:  dbb -c <config.yml> dump <jobname>\n")
		return 1
	}

	dbNames := runner.SplitCsv(*dbName)

	resolvedPass, err := runner.ResolveSecret(*dbPass)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: database pass: %v\n", err)
		return 1
	}

	storageCfg, err := config.ResolveStorageArg(globalConfigPaths, *storageProfile, *storagePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		return 1
	}

	job := config.JobConfig{
		Name:           "",
		Type:           *dbType,
		Host:           *dbHost,
		Port:           *dbPort,
		User:           *dbUser,
		Pass:           resolvedPass,
		Version:        *dbVersion,
		Checksum:       *checksumType,
		Compression:    &config.CompressionConfig{Type: *compressType, Level: *compressLevel},
		Storage:        storageCfg,
		EncryptionType: *encryptionType,
		Progress:       globalProgress,
		AuthSource:     *authSource,
	}
	if *ageRecipient != "" {
		job.EncryptionIdentities = strings.Split(*ageRecipient, ",")
	}
	if *agePass != "" {
		job.EncryptionIdentity = *agePass
		job.EncryptionIdentities = []string{*agePass}
	}
	if *gpgRecipient != "" {
		job.EncryptionIdentities = strings.Split(*gpgRecipient, ",")
	}
	if *gpgPass != "" {
		job.EncryptionIdentity = *gpgPass
	}
	if *opensslPass != "" {
		job.EncryptionIdentity = *opensslPass
	}
	resolvedIdentity, err := runner.ResolveSecret(job.EncryptionIdentity)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: encryption passphrase or identity: %v\n", err)
		return 1
	}
	job.EncryptionIdentity = resolvedIdentity
	for i := range job.EncryptionIdentities {
		resolved, err := runner.ResolveSecret(job.EncryptionIdentities[i])
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: encryption identity %d: %v\n", i+1, err)
			return 1
		}
		job.EncryptionIdentities[i] = resolved
	}
	if job.Backup == nil {
		job.Backup = &config.BackupConfig{}
	}
	job.Backup.Strategy = *strategy
	job.Backup.SchemaOnly = *schemaOnly
	job.SplitDB = *splitDB
	if *globalsOnly {
		job.Databases = &config.DatabaseList{Include: []string{"__globals__"}}
	}
	flagObjects := objects.Objects(objectFlags)
	flagOptions := objects.Options(optionFlags)
	if len(dbNames) > 0 && *dbName != "" {
		include := dbNames
		if *globalsOnly {
			// docs: include may mix __globals__ with real databases
			include = append(append([]string{}, dbNames...), "__globals__")
		}
		job.Databases = &config.DatabaseList{
			Include: include,
			Objects: flagObjects,
			Options: flagOptions,
		}
		if *dbExclude != "" {
			job.Databases.Exclude = runner.SplitCsv(*dbExclude)
		}
	} else if job.Databases != nil {
		job.Databases.Objects = objects.MergeObjects(job.Databases.Objects, flagObjects)
		job.Databases.Options = objects.MergeOptions(job.Databases.Options, flagOptions)
	}
	if *tablesInclude != "" || *tablesExclude != "" || *tablesSchemaOnly != "" {
		if job.Databases == nil {
			job.Databases = &config.DatabaseList{}
		}
		tf := &config.TableFilter{}
		if *tablesInclude != "" {
			tf.Include = runner.SplitCsv(*tablesInclude)
		}
		if *tablesExclude != "" {
			tf.Exclude = runner.SplitCsv(*tablesExclude)
		}
		if *tablesSchemaOnly != "" {
			if *tablesSchemaOnly == "*" {
				tf.SchemaOnly.All = true
			} else {
				tf.SchemaOnly.Tables = runner.SplitCsv(*tablesSchemaOnly)
			}
		}
		job.Databases.Tables = tf
	}
	if job.Databases != nil {
		if err := objects.Validate(job.Type, job.Databases.Objects, job.Databases.Options); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
			return 1
		}
	}
	if err := runManualDump(ctx, job); err != nil {
		return 1
	}
	return 0
}
