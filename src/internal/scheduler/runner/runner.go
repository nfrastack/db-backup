// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nfrastack/db-backup/internal/checksum"
	"github.com/nfrastack/db-backup/internal/compress"
	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/database"
	"github.com/nfrastack/db-backup/internal/database/common"
	"github.com/nfrastack/db-backup/internal/database/objects"
	"github.com/nfrastack/db-backup/internal/encrypt"
	"github.com/nfrastack/db-backup/internal/license"
	"github.com/nfrastack/db-backup/internal/log"
	"github.com/nfrastack/db-backup/internal/retention"
	"github.com/nfrastack/db-backup/internal/storage"
	versionPkg "github.com/nfrastack/db-backup/internal/version"
)

type connectivitySetter interface {
	SetConnectivity(*config.ConnectivityConfig)
}

type countingReader struct {
	r io.Reader
	n int64
}

type countingWriter struct{ n int64 }

type OutcomeSink func(o Outcome)

type ArtifactEvent struct {
	RunID         string
	StorageKey    string
	ArtifactPath  string
	Sidecar       *retention.Sidecar
	SidecarData   []byte
	Status        string
	ErrorCategory string
	ErrorMessage  string
	Job           config.JobConfig
}

type ArtifactSink func(ArtifactEvent)

type TaskEvent struct {
	Action        string
	RunID         string
	TaskID        string
	TaskSeq       int
	Phase         string
	Name          string
	Database      string
	Status        string
	Attempt       int
	OccurredAt    time.Time
	ErrorCategory string
	ErrorMessage  string
	Message       string
	MetricsJSON   string
}

type TaskSink func(TaskEvent)

type NotificationTaskSink func(config.JobConfig, TaskEvent)

type Outcome struct {
	JobName     string
	RunID       string
	Engine      string
	Trigger     string
	Maintenance bool
	OK          bool
	Duration    time.Duration
	Bytes       int64
	RawBytes    int64
	Checksum    string
	Server      common.ServerVersion
}

var (
	recordOutcome        OutcomeSink
	artifactSink         ArtifactSink
	taskSink             TaskSink
	taskEventsDefault    bool
	taskProgressDefault  bool
	notificationTaskSink NotificationTaskSink
	dryRun               atomic.Bool
)

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func DryRun() bool { return dryRun.Load() }

func encryptionAllowed(encType encrypt.Type) error {
	if encType == encrypt.None || encType == encrypt.Age {
		return nil
	}
	return license.AllowEncryption()
}

func incrementalAllowed() error {
	return license.AllowIncremental()
}

func resolveCompressionThreads(requested int, supported bool) int {
	if requested < 0 {
		return 1
	}
	return requested
}

func Run(ctx context.Context, job config.JobConfig, trigger string) (err error) {
	if log.Session() == "" {
		log.SetSession(RandomID(3))
	}
	if job.RunID == "" {
		job.RunID = RandomID(4)
	}
	if job.Journal != nil && job.Journal.Capture != nil {
		SetCaptureJob(job.Name, *job.Journal.Capture)
	}

	if stale, age := versionPkg.StaleDevBuild(time.Now()); stale {
		JLog(log.LevelWarn, job,
			fmt.Sprintf("dbb develop build is %d days old (built %s) and is likely stale. move to a stable release or rebuild from develop for latest fixes", age, versionPkg.BuildDate),
			"status", "warn", "build_date", versionPkg.BuildDate, "age_days", age)
	}

	ctx = common.WithLogFields(ctx, jobRunFields(job)...)
	start := time.Now()
	outcome := recordOutcome
	var outcomeBytes, outcomeRaw int64
	outcomeChecksum := ""
	var outcomeServer common.ServerVersion
	defer func() {
		if outcome != nil {
			outcome(Outcome{
				JobName:     job.Name,
				RunID:       job.RunID,
				Engine:      job.Type,
				Trigger:     trigger,
				Maintenance: job.Maintenance != "",
				OK:          err == nil,
				Duration:    time.Since(start),
				Bytes:       outcomeBytes,
				RawBytes:    outcomeRaw,
				Checksum:    outcomeChecksum,
				Server:      outcomeServer,
			})
		}
	}()

	port := job.Port
	if port == 0 {
		port = DefaultPort(job.Type)
	}

	dbName := ""
	if job.Databases != nil && len(job.Databases.Include) > 0 {
		dbName = strings.Join(job.Databases.Include, ",")
	}

	var filename string
	var storageResults string
	hookStage := ""
	hookErr := ""
	fanout := false
	defer func() {
		if fanout {
			return
		}
		status := "ok"
		if err != nil {
			status = "failed"
		}
		if hookErr == "" && err != nil {
			hookErr = err.Error()
		}
		extra := map[string]string{
			"DBB_STATUS": status,
		}
		if hookStage != "" {
			extra["DBB_STAGE"] = hookStage
		}
		if status == "failed" && hookErr != "" {
			extra["DBB_ERROR"] = hookErr
		}
		if filename != "" {
			extra["DBB_FILENAME"] = filename
		}
		if storageResults != "" {
			extra["DBB_STORAGE_RESULTS"] = storageResults
		}
		RunHooks(job, "post", "backup", dbName, extra)
	}()
	fail := func(stage string, ferr error) error {
		hookStage = stage
		if ferr != nil {
			hookErr = ferr.Error()
		}
		return LogFail(job, "backup failed", stage, ferr)
	}

	resolvedPass, secretErr := ResolveSecret(job.Pass)
	if secretErr != nil {
		return fail("secret", fmt.Errorf("resolve database pass: %w", secretErr))
	}
	pass := resolvedPass

	if job.Databases != nil && len(job.Databases.Include) > 1 &&
		containsGlobals(job.Databases.Include) {
		fanout = true
		var rest []string
		for _, d := range job.Databases.Include {
			if !strings.Contains(d, "__globals__") {
				rest = append(rest, d)
			}
		}
		if len(rest) > 0 {
			sub := job
			sub.Databases = &config.DatabaseList{Include: rest}
			if err := Run(ctx, sub, trigger); err != nil {
				return err
			}
		}
		globJob := job
		globJob.Databases = &config.DatabaseList{Include: []string{"__globals__"}}
		if err := Run(ctx, globJob, trigger); err != nil {
			return err
		}
		return nil
	}

	if _, err := database.BuildTLSConfig(job.TLS); err != nil {
		return fail("tls", err)
	}

	splitting := job.SplitDB && job.Databases != nil && shouldSplitDatabases(job.Databases.Include)
	if !splitting {
		RunHooks(job, "pre", "backup", dbName, nil)
	}

	if splitting {
		fanout = true
		dbs := splitDatabaseList(job.Databases.Include)
		if hasAllToken(job.Databases.Include) {
			JLog(log.LevelDebug, job, "listing databases",
				"status", "debug", "step", "list", "target", fmt.Sprintf("%s://%s:%d", job.Type, job.Host, port))
			allDBs, err := database.ListDatabases(job.Type, job.Host, port, job.User, pass, job.AuthSource, job.TLS)
			if err != nil {
				return fail("list", err)
			}
			JLog(log.LevelDebug, job, "listed databases",
				"status", "debug", "step", "list", "count", len(allDBs))
			dbs = expandAllInclude(allDBs, job.Databases)
			if len(job.Databases.Exclude) > 0 {
				JLog(log.LevelInfo, job, "applied database exclusions",
					"status", "skipped", "step", "list", "excluded", strings.Join(job.Databases.Exclude, ","))
			}
			if len(dbs) == 0 {
				JLog(log.LevelWarn, job, "no databases left to back up after exclusions",
					"status", "warn", "step", "list")
			}
		}
		JLog(log.LevelInfo, job, "splitting into per-database backups",
			"status", "starting", "split", "true", "dbs", len(dbs))
		for _, name := range dbs {
			sub := job
			sub.Databases = &config.DatabaseList{
				Include: []string{name},
				Objects: objects.MergeObjects(nil, job.Databases.Objects),
				Options: objects.MergeOptions(nil, job.Databases.Options),
			}
			sub.SplitDB = false
			if err := Run(ctx, sub, trigger); err != nil {
				return err
			}
		}

		if hasAllToken(job.Databases.Include) && strings.HasPrefix(strings.ToLower(job.Type), "postgres") {
			globJob := job
			globJob.Databases = &config.DatabaseList{Include: []string{"__globals__"}}
			globJob.SplitDB = false
			if err := Run(ctx, globJob, trigger); err != nil {
				return err
			}
		}
		return nil
	}

	ct := compress.Parse(job.Compression.Type)
	csType := checksum.Parse(job.Checksum)
	storageBackend := job.Storage.Backend
	storagePath := job.Storage.Path
	if storagePath == "" && strings.EqualFold(storageBackend, "filesystem") {
		return fail("storage", errors.New("no storage path configured (set --storage-path or storage.path)"))
	}

	now := time.Now()
	if FilenameLoc != nil {
		now = now.In(FilenameLoc)
	}

	if job.Backup == nil {
		job.Backup = &config.BackupConfig{}
	}
	strat := job.Backup.EffectiveStrategy()

	if dbName == "__globals__" && strat != "full" {
		JLog(log.LevelWarn, job, "globals always use full strategy - ignoring incremental/differential",
			"status", "warn", "strategy", strat, "db", dbName)
		strat = "full"
	}

	if strat != "full" && job.Databases != nil && hasAllToken(job.Databases.Include) && !job.SplitDB {
		return fail("strategy",
			fmt.Errorf("strategy %q is not supported with databases.include containing ALL without split_db: true - set split_db: true to run per-database %s backups", strat, strat))
	}

	if !job.SplitDB && job.Databases != nil && hasAllToken(job.Databases.Include) && (len(job.Databases.Exclude) > 0 || len(job.Databases.Include) > 1) {
		JLog(log.LevelDebug, job, "listing databases",
			"status", "debug", "step", "list", "target", fmt.Sprintf("%s://%s:%d", job.Type, job.Host, port))
		allDBs, err := database.ListDatabases(job.Type, job.Host, port, job.User, pass, job.AuthSource, job.TLS)
		if err != nil {
			return fail("list", err)
		}
		kept := expandAllInclude(allDBs, job.Databases)
		if len(job.Databases.Exclude) > 0 {
			JLog(log.LevelInfo, job, "applied database exclusions",
				"status", "skipped", "step", "list", "excluded", strings.Join(job.Databases.Exclude, ","))
		}
		if len(kept) == 0 {
			JLog(log.LevelWarn, job, "no databases left to back up after exclusions",
				"status", "warn", "step", "list")
			return nil
		}
		cp := *job.Databases
		cp.Include = kept
		job.Databases = &cp
	}

	configuredStrat := strat

	encType := encrypt.Parse(job.EncryptionType)
	if err := encryptionAllowed(encType); err != nil {
		return fail("encryption",
			fmt.Errorf("%s encryption is not available in the Community edition (%s)", encType, err))
	}

	switch strings.ToLower(storageBackend) {
	case "azure", "gcs":
		if err := license.AllowStorage(); err != nil {
			g := license.Enabled(license.FeatureStorage)
			license.Notice(license.FeatureStorage, g)
			return fail("storage",
				fmt.Errorf("%s storage is not available in the Community edition (%s)", storageBackend, err))
		}
	}

	if job.Storage.User != "" {
		currentUser := os.Getenv("USER")
		if currentUser == "" {
			currentUser = "root"
		}
		if currentUser != "root" && currentUser != job.Storage.User {
			JLog(log.LevelWarn, job, "running user may not own written files",
				"status", "warn", "user", currentUser, "storage_user", job.Storage.User)
		}
	}

	multi := len(job.StorageProfiles) > 0
	abortOnFailure := strings.EqualFold(strings.TrimSpace(job.OnStorageFailure), "abort")
	firstProfile := ""
	if multi {
		firstProfile = job.StorageProfiles[0].StorageProfile
	}
	var st storage.Storage
	if dryRun.Load() {
		JLog(log.LevelInfo, job, "dry-run: skipping storage backend initialisation",
			"status", "starting", "step", "storage", "backend", storageBackend)
	} else if multi {
		if job.Storage == nil {
			JLog(log.LevelWarn, job, "no primary storage configured - chain reads skipped",
				"status", "warn", "step", "storage")
		} else if primary, err := storage.New(storage.Backend(job.Storage.Backend), StorageOpts(job.Storage)); err != nil {
			JLog(log.LevelWarn, job, "primary storage unavailable - chain reads skipped, secondaries still attempted",
				"status", "warn", "step", "storage", "storage_profile", firstProfile, "error", err.Error())
		} else {
			st = primary
		}
	} else {
		var err error
		st, err = storage.New(storage.Backend(storageBackend), StorageOpts(job.Storage))
		if err != nil {
			return fail("storage", err)
		}
	}

	if multi {
		if err := config.ValidateStorageProfiles(&job, nil); err != nil {
			return fail("storage", err)
		}
		if dryRun.Load() {
			JLog(log.LevelInfo, job, "dry-run: skipping storage backend initialisation",
				"status", "starting", "step", "storage", "profiles", len(job.StorageProfiles))
		}
	}

	if strat != "full" && dbName != "" {
		if err := license.AllowIncremental(); err != nil {
			g := license.Enabled(license.FeatureIncremental)
			license.Notice(license.FeatureIncremental, g)
			JLog(log.LevelWarn, job, "incremental/differential is not available in the Community edition - falling back to a full backup",
				"status", "warn", "strategy", strat, "reason", err.Error())
			strat = "full"
		} else if !incrementalEngineRegistered(job.Type) {
			return fail("strategy",
				fmt.Errorf("strategy %q is not supported for %s (incremental/differential not implemented - use strategy: full)", strat, job.Type))
		} else if err := database.CheckIncrementalSupport(ctx, job.Type, job.Host, port, job.User, pass, dbName, job.AuthSource, job.TLS); err != nil {
			JLog(log.LevelWarn, job, "incremental support unavailable, falling back to full backup",
				"status", "warn", "strategy", strat, "error", err.Error())
			strat = "full"
		} else {
			JLog(log.LevelDebug, job, "incremental support probe passed",
				"status", "debug", "step", "position", "strategy", strat, "engine", job.Type)
		}
	}

	chainDepth := 0
	if strat != "full" && st == nil {
		JLog(log.LevelWarn, job, "primary storage unreachable at chain-check time - resetting incremental to full",
			"status", "warn", "strategy", strat)
		strat = "full"
	}
	if strat != "full" {
		chain := chainInfo(st, job.Type, dbName, job.Host)
		chainDepth = chain.Depth
		if reason := shouldResetChain(job.Backup, chain); reason != "" {
			JLog(log.LevelInfo, job, "full backup (chain reset)",
				"status", "starting", "strategy", strat, "full_reset", true, "reason", reason, "chain_depth", chain.Depth)
			strat = "full"
		}
	}

	since := ""
	if strat != "full" && positionAnchored(job.Type) && st != nil {
		since = findLastPosition(st, job.Type, dbName, job.Host, strat)
		if since == "" {
			JLog(log.LevelWarn, job, "no incremental anchor found, falling back to full backup",
				"status", "warn", "configured_strategy", configuredStrat,
				"reason", "no previous backup with a recorded position (binary logging disabled or chain purged?)")
			strat = "full"
		}
	}

	filename = expandFilename(job.Backup.Filename, job, dbName, strat, now)
	filename += database.FormatExtension(job.Type)
	filename += compress.Extension(ct)
	if encType != encrypt.None {
		filename += encrypt.Extension(encType)
	}
	if !dryRun.Load() && st != nil {
		if entries, err := st.List(ctx, ""); err == nil {
			taken := make(map[string]bool, len(entries))
			for _, e := range entries {
				taken[e.Path] = true
				taken[strings.TrimSuffix(e.Path, ".json")] = true
			}
			if final := database.UniqueBackupName(filename, func(c string) bool { return taken[c] }); final != filename {
				JLog(log.LevelWarn, job, "backup filename collision - renaming",
					"status", "warn", "step", "upload", "original", filename, "renamed", final)
				filename = final
			}
		}
	}

	baseFile := ""
	if !dryRun.Load() && strat != "full" && st != nil {
		if strat == "differential" {
			baseFile = findLastFullBackup(st, job.Type, dbName, job.Host)
		} else {
			baseFile = findLastChainParent(st, job.Type, dbName, job.Host)
		}
		if baseFile != "" {
			JLog(log.LevelDebug, job, "chain parent resolved",
				"status", "debug", "step", "position", "base", baseFile)
		}
	}

	var multiSucceeded []bool

	encHasher, err := checksum.New(csType, io.Discard)
	if err != nil {
		return fail("checksum", err)
	}

	rawHasher, err := checksum.New(csType, io.Discard)
	if err != nil {
		return fail("checksum", err)
	}

	comp, err := compress.New(ct)
	if err != nil {
		return fail("compress", err)
	}

	compOpts := compress.Options{Threads: job.Compression.Threads, Rsyncable: job.Compression.Rsyncable}
	if ct == compress.XZip || ct == compress.Bzip2 {
		if compOpts.Threads > 1 || compOpts.Rsyncable {
			JLog(log.LevelWarn, job, "parallel compression / rsyncable not supported for "+string(ct)+" - ignoring",
				"status", "warn", "compression", string(ct))
			compOpts = compress.Options{}
		}
	} else {
		compOpts.Threads = resolveCompressionThreads(compOpts.Threads, true)
	}

	enc, err := encrypt.New(encType, job.EncryptionIdentity, job.EncryptionIdentities...)
	if err != nil {
		return fail("encrypt", err)
	}

	taskSeqByID := make(map[string]int)
	taskNameByID := make(map[string]string)
	startedTasks := make(map[string]bool)
	finishedTasks := make(map[string]bool)
	var taskMu sync.Mutex
	phaseTaskID := func(phase string) string {
		if dbName == "" {
			return phase
		}
		return phase + "@" + dbName
	}
	emitTask := func(action, taskID, status, category, message string) {
		taskID = phaseTaskID(taskID)
		if taskSeqByID[taskID] == 0 {
			return
		}
		emitTaskEvent(job, TaskEvent{
			Action: action, RunID: job.RunID, TaskID: taskID, TaskSeq: taskSeqByID[taskID],
			Phase: "phase", Name: taskNameByID[taskID], Database: dbName, Status: status, Attempt: 1,
			OccurredAt: time.Now().UTC(), ErrorCategory: category, ErrorMessage: message,
		})
	}
	startTask := func(taskID string) {
		taskMu.Lock()
		defer taskMu.Unlock()
		if startedTasks[taskID] {
			return
		}
		startedTasks[taskID] = true
		emitTask("start", taskID, "running", "", "")
	}
	finishTask := func(taskID, status, category, message string) {
		taskMu.Lock()
		defer taskMu.Unlock()
		if finishedTasks[taskID] {
			return
		}
		finishedTasks[taskID] = true
		emitTask("finish", taskID, status, category, message)
	}
	addTask := func(taskID string, seq int, name string) {
		taskID = phaseTaskID(taskID)
		taskSeqByID[taskID] = seq
		taskNameByID[taskID] = name
		emitTaskEvent(job, TaskEvent{
			Action: "create", RunID: job.RunID, TaskID: taskID, TaskSeq: seq,
			Phase: "phase", Name: name, Database: dbName, Status: "queued", Attempt: 1, OccurredAt: time.Now().UTC(),
		})
	}
	addTask("dump", 1, "Dump")
	if ct != compress.None {
		addTask("compress", 2, "Compress")
	}
	if encType != encrypt.None {
		addTask("encrypt", 3, "Encrypt")
	}
	addTask("upload", 4, "Upload")
	if csType != checksum.None {
		addTask("sidecar", 5, "Sidecar")
	}
	defer func() {
		taskMu.Lock()
		type pendingTask struct {
			id, status, message string
		}
		var unfinished []pendingTask
		for taskID := range taskSeqByID {
			if finishedTasks[taskID] {
				continue
			}
			if startedTasks[taskID] {
				unfinished = append(unfinished, pendingTask{id: taskID, status: "interrupted", message: "task did not complete"})
			} else {
				unfinished = append(unfinished, pendingTask{id: taskID, status: "skipped", message: "task was not started"})
			}
		}
		taskMu.Unlock()
		for _, task := range unfinished {
			finishTask(task.id, task.status, "runner", task.message)
		}
	}()

	if encType != encrypt.None {
		JLog(log.LevelInfo, job, "encrypting backup",
			"status", "starting", "encryption", string(encType))
	}

	if common.MethodOf(job.Connectivity) != config.MethodNone {
		if strings.EqualFold(job.Type, "sqlite") || strings.EqualFold(job.Type, "sqlite3") {
			path := job.Host
			if path == "localhost" || path == "" {
				path = dbName
			}
			if err := common.FilePerms(path); err != nil {
				return fail("connect", err)
			}
		} else {
			checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := common.TCPDialContext(checkCtx, job.Host, port)
			cancel()
			if err != nil {
				return fail("connect", err)
			}
		}
	}

	opStart := time.Now()

	checkSpoolSpace(job)

	prog := newProgress(job, storagePath+"/"+filename, job.Progress)
	prog.start()
	defer prog.finish()
	var onTable func(db, table string)
	onTable = func(db, table string) {
		prog.setTable(db, table)
		if taskProgressEnabled(job) {
			emitTaskEvent(job, TaskEvent{
				Action: "progress", RunID: job.RunID, TaskID: phaseTaskID("dump"), TaskSeq: taskSeqByID[phaseTaskID("dump")],
				Phase: "phase", Name: taskNameByID[phaseTaskID("dump")], Status: "running", Attempt: 1,
				OccurredAt: time.Now().UTC(), Message: db + "." + table,
			})
		}
	}

	pr, pw := io.Pipe()
	type stageTimings struct {
		dump, comp, enc time.Duration
		rawSize         int64
	}
	timingCh := make(chan stageTimings, 1)
	JLog(log.LevelDebug, job, "connecting to database",
		"status", "debug", "step", "connect", "target", fmt.Sprintf("%s://%s:%d", job.Type, job.Host, port), "engine", job.Type)
	startTask("dump")
	if ct != compress.None {
		startTask("compress")
	}
	if encType != encrypt.None {
		startTask("encrypt")
	}
	go func() {
		encWriter, err := enc.Encrypt(pw)
		if err != nil {
			finishTask("encrypt", "failed", "encrypt", strings.ReplaceAll(strings.TrimSpace(err.Error()), "\n", " "))
			pw.CloseWithError(withStage(fmt.Errorf("encrypt: %w", err), "encrypt"))
			return
		}
		encMW := io.MultiWriter(encWriter, encHasher)

		compWriter, err := comp.Compress(encMW, job.Compression.Level, compOpts)
		if err != nil {
			finishTask("compress", "failed", "compress", strings.ReplaceAll(strings.TrimSpace(err.Error()), "\n", " "))
			pw.CloseWithError(withStage(fmt.Errorf("compress: %w", err), "compress"))
			return
		}
		rawCounter := &countingWriter{}
		mw := io.MultiWriter(compWriter, rawHasher, rawCounter)

		tDumpStart := time.Now()
		var tableFilter *config.TableFilter
		if job.Databases != nil && job.Databases.Tables != nil {
			tableFilter = job.Databases.Tables
		}
		globalSchemaOnly := job.Backup != nil && job.Backup.SchemaOnly
		if strat == "full" {
			JLog(log.LevelDebug, job, "dumping database",
				"status", "debug", "step", "dump", "db", dbName, "target", fmt.Sprintf("%s://%s:%d", job.Type, job.Host, port))
			if err := dumpTo(ctx, mw, job, port, pass, dbName, tableFilter, globalSchemaOnly, job.TLS, onTable); err != nil {
				finishTask("dump", "failed", errorStage(err), strings.ReplaceAll(strings.TrimSpace(err.Error()), "\n", " "))
				pw.CloseWithError(err)
				return
			}
		} else {
			JLog(log.LevelDebug, job, "running incremental/differential dump",
				"status", "debug", "step", "dump", "strategy", strat, "since", since, "chain_depth", chainDepth)
			incrCtx := ctx
			if job.InfluxMode != "" {
				incrCtx = common.WithBackupMode(ctx, job.InfluxMode)
			}
			if err := database.RunBackup(incrCtx, mw, database.BackupOptions{
				Type:       job.Type,
				Host:       job.Host,
				Port:       port,
				User:       job.User,
				Pass:       pass,
				DB:         dbName,
				AuthSource: job.AuthSource,
				TLS:        job.TLS,
				Strategy:   database.Strategy(strat),
				Since:      since,
				Objects:    job.Databases.Objects,
				Options:    job.Databases.Options,
				HasObjects: job.Databases != nil,
			}); err != nil {
				finishTask("dump", "failed", errorStage(err), strings.ReplaceAll(strings.TrimSpace(err.Error()), "\n", " "))
				pw.CloseWithError(withStage(fmt.Errorf("incremental %s: %w", strat, err), "dump"))
				return
			}
		}
		tDumpEnd := time.Now()
		finishTask("dump", "succeeded", "", "")

		if err := compWriter.Close(); err != nil {
			finishTask("compress", "failed", "compress", strings.ReplaceAll(strings.TrimSpace(err.Error()), "\n", " "))
			pw.CloseWithError(withStage(fmt.Errorf("compress close: %w", err), "compress"))
			return
		}
		tCompEnd := time.Now()
		if ct != compress.None {
			finishTask("compress", "succeeded", "", "")
		}
		if timingsEnabled(job) {
			JLog(log.LevelDebug, job, "compressed data",
				"status", "debug", "step", "compress", "bytes", rawCounter.n, "timing", timingField("duration", tCompEnd.Sub(tDumpEnd)))
		}

		if err := encWriter.Close(); err != nil {
			finishTask("encrypt", "failed", "encrypt", strings.ReplaceAll(strings.TrimSpace(err.Error()), "\n", " "))
			pw.CloseWithError(withStage(fmt.Errorf("encrypt close: %w", err), "encrypt"))
			return
		}
		tEncEnd := time.Now()
		if encType != encrypt.None {
			finishTask("encrypt", "succeeded", "", "")
		}
		if encType != encrypt.None && timingsEnabled(job) {
			JLog(log.LevelDebug, job, "encrypted data",
				"status", "debug", "step", "encrypt", "type", string(encType), "timing", timingField("duration", tEncEnd.Sub(tCompEnd)))
		}

		pw.Close()

		timingCh <- stageTimings{
			dump:    tDumpEnd.Sub(tDumpStart),
			comp:    tCompEnd.Sub(tDumpEnd),
			enc:     tEncEnd.Sub(tCompEnd),
			rawSize: rawCounter.n,
		}
	}()

	uploadStart := time.Now()
	startTask("upload")
	var n int64
	if dryRun.Load() {
		cr := &countingReader{r: prog.reader(pr)}
		_, copyErr := io.Copy(io.Discard, cr)
		n = cr.n
		if copyErr != nil {
			finishTask("upload", "failed", errorStage(copyErr), strings.ReplaceAll(strings.TrimSpace(copyErr.Error()), "\n", " "))
			pr.Close()
			prog.finish()
			select {
			case <-timingCh:
			case <-ctx.Done():
			default:
			}
			return fail(errorStage(copyErr), copyErr)
		}
		JLog(log.LevelInfo, job, "dry-run: skipped upload",
			"status", "complete", "step", "upload", "target", storagePath+"/"+filename, "bytes", n)
		finishTask("upload", "skipped", "dry_run", "upload skipped")
	} else if !multi {
		JLog(log.LevelDebug, job, "writing backup to storage",
			"status", "debug", "step", "upload", "target", storagePath+"/"+filename,
			"backend", storageBackend, "bucket", job.Storage.Bucket, "endpoint", storageEndpointHost(job.Storage))
		cr := &countingReader{r: prog.reader(pr)}
		var err error
		n, err = st.Upload(ctx, filename, cr)
		if n == 0 {
			n = cr.n
		}
		if err != nil {
			finishTask("upload", "failed", errorStage(err), strings.ReplaceAll(strings.TrimSpace(err.Error()), "\n", " "))
			pr.Close()
			prog.finish()
			select {
			case <-timingCh:
			case <-ctx.Done():
			default:
			}
			return fail(errorStage(err), err)
		}
	} else {
		var succeeded []bool
		var msummary string
		var merr error
		n, succeeded, msummary, merr = UploadToProfiles(ctx, job, filename, prog.reader(pr), abortOnFailure)
		if msummary != "" {
			storageResults = msummary
		}
		if merr != nil {
			finishTask("upload", "failed", errorStage(merr), strings.ReplaceAll(strings.TrimSpace(merr.Error()), "\n", " "))
			pr.Close()
			prog.finish()
			select {
			case <-timingCh:
			case <-ctx.Done():
			default:
			}
			return merr
		}
		multiSucceeded = succeeded
	}
	finishTask("upload", "succeeded", "", "")
	uploadTime := time.Since(uploadStart)
	if timingsEnabled(job) {
		JLog(log.LevelDebug, job, "uploaded backup",
			"status", "debug", "step", "upload", "bytes", n, "timing", timingField("duration", uploadTime))
	}
	pr.Close()
	prog.finish()
	var timing stageTimings
	select {
	case timing = <-timingCh:
	case <-time.After(5 * time.Second):
		JLog(log.LevelWarn, job, "timing collection timed out",
			"status", "warn", "step", "timing")
	case <-ctx.Done():
		JLog(log.LevelWarn, job, "timing collection cancelled",
			"status", "warn", "step", "timing")
	}
	totalTime := time.Since(opStart)
	outcomeBytes, outcomeRaw = n, timing.rawSize
	if csType != checksum.None {
		outcomeChecksum = job.Checksum
	}

	fields := []any{
		"status", "complete",
		"strategy", strat,
		"file", storagePath + "/" + filename,
		"size", formatSize(n, sizeUnit(job)),
	}
	if timingsEnabled(job) {
		var pairs []any
		pairs = append(pairs, "dump", timing.dump)
		if ct != compress.None {
			pairs = append(pairs, "comp", timing.comp)
		}
		if encType != encrypt.None {
			pairs = append(pairs, "encrypt", timing.enc)
		}
		pairs = append(pairs, "upload", uploadTime, "total", totalTime)
		fields = append(fields, "timing", timingField(pairs...))
	}
	JLog(log.LevelInfo, job, "backup complete", fields...)

	if !dryRun.Load() {
		if multi {
			LinkLatestProfiles(job, dbName, filename, multiSucceeded)
		} else {
			createLatestSymlink(job, dbName, storagePath, filename)
		}
	}

	if csType != checksum.None {
		sum := encHasher.Sum()
		rawSum := rawHasher.Sum()
		chks := map[string]string{
			"compressed_" + job.Checksum:   sum,
			"uncompressed_" + job.Checksum: rawSum,
		}

		if configuredStrat != "full" && strings.HasPrefix(strings.ToLower(job.Type), "postgres") &&
			dbName != "" && dbName != "__globals__" && dbName != "ALL" {
			if err := incrementalAllowed(); err != nil {
				JLog(log.LevelDebug, job, "postgres logical slots skipped - incremental is not available in the Community edition",
					"status", "debug", "reason", err.Error())
			} else if err := database.PgEnsureLogicalSlots(ctx, job.Host, port, job.User, pass, dbName); err != nil {
				JLog(log.LevelDebug, job, "postgres logical slots", "status", "debug", "error", err.Error())
			} else {
				JLog(log.LevelDebug, job, "postgres logical slots ready",
					"status", "debug", "slots", []string{"dbbackup_incr_" + dbName, "dbbackup_diff_" + dbName})
			}
		}

		backupProtocol := common.TakeBackupProtocol(
			common.ProtocolKey(job.Host, port, job.User, dbName))

		var serverMeta *retention.ServerMeta
		if sv, serr := database.ServerVersion(ctx, job.Type, job.Host, port, job.User, pass, dbName, job.AuthSource, job.TLS); serr == nil && (sv.Engine != "" || sv.Version != "") {
			outcomeServer = sv
			serverMeta = &retention.ServerMeta{Engine: sv.Engine, Version: sv.Version, Arch: sv.Arch}
		} else if serr != nil {
			JLog(log.LevelTrace, job, "server version unavailable",
				"status", "debug", "error", serr.Error())
		}

		sc := &retention.Sidecar{
			Base:          baseFile,
			Format:        retention.FormatName,
			SchemaVersion: retention.SchemaVersion,
			Tool: &retention.ToolMeta{
				Name:     "db-backup",
				Version:  version,
				Edition:  license.Edition(),
				Hostname: Hostname(),
			},
			Trigger:         trigger,
			SessionID:       log.Session(),
			RunID:           job.RunID,
			Status:          "ok",
			DurationMs:      totalTime.Milliseconds(),
			RawSize:         timing.rawSize,
			Strategy:        strat,
			Protocol:        backupProtocol,
			Type:            job.Type,
			DB:              dbName,
			Host:            job.Host,
			Server:          serverMeta,
			Timestamp:       now.Format(time.RFC3339),
			Checksums:       chks,
			Size:            n,
			Compress:        string(ct),
			CompressLevel:   job.Compression.Level,
			CompressThreads: compOpts.Threads,
			Rsyncable:       job.Compression.Rsyncable,
			ChainDepth:      chainDepth,
			FileName:        filename,
		}

		if job.Name != "" {
			sc.Job = &retention.JobMeta{
				Name:     job.Name,
				Schedule: job.Schedule.Describe(),
			}
		}

		if job.Backup != nil && job.Backup.SchemaOnly {
			sc.SchemaOnly = true
		}
		if job.Databases != nil && job.Databases.Tables != nil {
			tf := job.Databases.Tables
			tm := &retention.TableMeta{}
			if len(tf.Include) > 0 {
				tm.Include = tf.Include
			}
			if len(tf.Exclude) > 0 {
				tm.Exclude = tf.Exclude
			}
			if tf.SchemaOnly.All {
				tm.SchemaOnly = []string{"*"}
			} else if len(tf.SchemaOnly.Tables) > 0 {
				tm.SchemaOnly = tf.SchemaOnly.Tables
			}
			if tm.Include != nil || tm.Exclude != nil || tm.SchemaOnly != nil {
				sc.Tables = tm
			}
		}

		if job.Databases != nil {
			if snap := job.Databases.Objects.Snapshot(); len(snap) > 0 {
				sc.Objects = snap
				if spec, ok := objects.Lookup(job.Type); ok {
					sc.ObjectsEngine = spec.Name
				} else {
					sc.ObjectsEngine = job.Type
				}
			}
			if len(job.Databases.Options) > 0 {
				opts := make(map[string]string, len(job.Databases.Options))
				for k, v := range job.Databases.Options {
					if strings.EqualFold(strings.TrimSpace(v), "unset") {
						continue
					}
					opts[k] = v
				}
				if len(opts) > 0 {
					sc.Options = opts
					if sc.ObjectsEngine == "" {
						if spec, ok := objects.Lookup(job.Type); ok {
							sc.ObjectsEngine = spec.Name
						} else {
							sc.ObjectsEngine = job.Type
						}
					}
				}
			}
		}

		if sc.SchemaOnly && (strings.HasPrefix(strings.ToLower(job.Type), "mongo") || strings.HasPrefix(strings.ToLower(job.Type), "redis")) {
			msg := "schema_only ignored for " + job.Type + " (no schema)"
			JLog(log.LevelWarn, job, "schema_only ignored", "status", "warn", "detail", msg)
			sc.Notes = append(sc.Notes, msg)
		}

		if encType != encrypt.None {
			em := &retention.EncryptionMeta{
				Type: string(encType),
			}
			if job.EncryptionIdentity != "" {
				em.Passphrase = true
			} else {
				em.Recipients = job.EncryptionIdentities
			}
			sc.Encryption = em
		}

		if !dryRun.Load() && configuredStrat != "full" {
			if err := incrementalAllowed(); err != nil {
				JLog(log.LevelDebug, job, "position capture skipped - incremental is not available in the Community edition",
					"status", "debug", "step", "position", "reason", err.Error())
			} else {
				tPos := time.Now()
				if pos, err := database.GetPosition(ctx, job.Type, job.Host, port, job.User, pass, dbName, job.AuthSource, job.TLS); err == nil && pos != "" {
					sc.Position = pos
					if timingsEnabled(job) {
						JLog(log.LevelDebug, job, "captured position",
							"status", "debug", "step", "position", "position", pos, "timing", timingField("duration", time.Since(tPos)))
					}
				} else if err != nil {
					JLog(log.LevelDebug, job, "backup position not recorded",
						"status", "debug", "step", "position", "error", err.Error())
				}
			}
		}
		if !dryRun.Load() {
			startTask("sidecar")
			sidecarData, err := retention.MarshalSidecar(sc)
			if err != nil {
				finishTask("sidecar", "failed", "sidecar", strings.ReplaceAll(strings.TrimSpace(err.Error()), "\n", " "))
				return fail("sidecar", err)
			}
			sidecarWritten := false
			artifactPath := filename
			if storagePath != "" {
				artifactPath = storagePath + "/" + filename
			}
			if multi {
				ssummary, serr := WriteProfileSidecars(job, filename, sc, sidecarData, multiSucceeded, abortOnFailure)
				if ssummary != "" {
					if storageResults != "" {
						storageResults += "; "
					}
					storageResults += ssummary
				}
				if serr != nil {
					finishTask("sidecar", "failed", "sidecar", strings.ReplaceAll(strings.TrimSpace(serr.Error()), "\n", " "))
					return fail("sidecar", serr)
				}
				sidecarWritten = true
			} else {
				tSidecar := time.Now()
				err := retention.WriteSidecarBytes(st, filename, sidecarData)
				if err != nil {
					JLog(log.LevelWarn, job, "sidecar write failed", "status", "warn", "error", err.Error())
					finishTask("sidecar", "failed", "sidecar", strings.ReplaceAll(strings.TrimSpace(err.Error()), "\n", " "))
					EmitArtifactEvent(ArtifactEvent{
						RunID: job.RunID, StorageKey: storageBackend, ArtifactPath: artifactPath,
						Sidecar: sc, SidecarData: sidecarData, Status: "failed",
						ErrorCategory: "sidecar", ErrorMessage: strings.ReplaceAll(strings.TrimSpace(err.Error()), "\n", " "),
						Job: job,
					})
					return fail("sidecar", err)
				}
				sidecarWritten = true
				if timingsEnabled(job) {
					JLog(log.LevelDebug, job, "sidecar written",
						"status", "debug", "step", "sidecar",
						"file", filename+".json", "timing", timingField("duration", time.Since(tSidecar)))
				}
			}
			if sidecarWritten && !multi {
				EmitArtifact(job, job.RunID, storageBackend, artifactPath, sc, sidecarData)
			}
			if sidecarWritten {
				finishTask("sidecar", "succeeded", "", "")
			}
		}
	}
	return nil
}

func SetDryRun(v bool) { dryRun.Store(v) }

func SetOutcomeSink(f OutcomeSink) { recordOutcome = f }
func GetOutcomeSink() OutcomeSink { return recordOutcome }

var outcomeCache sync.Map
var outcomeCacheOnce sync.Once

func CacheOutcomeSink() {
	outcomeCacheOnce.Do(func() {
		prev := GetOutcomeSink()
		SetOutcomeSink(func(o Outcome) {
			if o.RunID != "" {
				outcomeCache.Store(o.RunID, o)
			}
			if prev != nil {
				prev(o)
			}
		})
	})
}

func TakeOutcome(runID string) (Outcome, bool) {
	if runID == "" {
		return Outcome{}, false
	}
	value, ok := outcomeCache.LoadAndDelete(runID)
	if !ok {
		return Outcome{}, false
	}
	outcome, ok := value.(Outcome)
	return outcome, ok
}

func SetArtifactSink(f ArtifactSink) { artifactSink = f }

func SetTaskSink(f TaskSink) { taskSink = f }

func SetNotificationTaskSink(f NotificationTaskSink) { notificationTaskSink = f }

var captureMu sync.RWMutex
var captureDefault = log.LevelWarn
var captureFloors = make(map[string]log.Level)
var captureWarned = make(map[string]bool)

func parseCaptureLevel(s string) log.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "trace":
		return log.LevelTrace
	case "debug":
		return log.LevelDebug
	case "info":
		return log.LevelInfo
	case "error":
		return log.LevelError
	case "none":
		return log.LevelNone
	case "warn", "warning":
		return log.LevelWarn
	default:
		return log.LevelWarn
	}
}

func SetCaptureDefault(levelName string) {
	captureMu.Lock()
	captureDefault = parseCaptureLevel(levelName)
	captureMu.Unlock()
}

func SetCaptureJob(name, levelName string) {
	captureMu.Lock()
	defer captureMu.Unlock()
	if name == "" || levelName == "" {
		delete(captureFloors, name)
		return
	}
	if license.Community() {
		if !captureWarned[name] {
			captureWarned[name] = true
			log.Warn("backup", "journal capture tuning requires a Supporter license; using default", "job", name)
		}
		return
	}
	captureFloors[name] = parseCaptureLevel(levelName)
}

func CaptureFloorForJob(name string) log.Level {
	captureMu.RLock()
	defer captureMu.RUnlock()
	if lvl, ok := captureFloors[name]; ok {
		return lvl
	}
	return captureDefault
}

func SetTaskLogging(events, progress bool) {
	taskEventsDefault = events
	taskProgressDefault = progress
}

func taskEventsEnabled(job config.JobConfig) bool {
	if job.Log != nil && job.Log.Events != nil {
		return *job.Log.Events
	}
	return taskEventsDefault
}

func taskProgressEnabled(job config.JobConfig) bool {
	if job.Log != nil && job.Log.Progress != nil {
		return *job.Log.Progress
	}
	return taskProgressDefault
}

func emitTaskEvent(job config.JobConfig, event TaskEvent) {
	if taskSink != nil {
		taskSink(event)
	}
	if notificationTaskSink != nil {
		notificationTaskSink(job, event)
	}
	if event.Action == "create" {
		return
	}
	if event.Action == "progress" {
		if !taskProgressEnabled(job) {
			return
		}
		JLog(log.LevelDebug, job, "task progress",
			"status", "progress", "task_id", event.TaskID, "task_seq", event.TaskSeq,
			"task_status", event.Status, "message", event.Message)
		return
	}
	if !taskEventsEnabled(job) {
		return
	}
	level := log.LevelInfo
	if event.Status == "failed" || event.Status == "cancelled" || event.Status == "interrupted" || event.Status == "timed_out" {
		level = log.LevelError
	}
	fields := []any{
		"status", event.Status, "task_id", event.TaskID, "task_seq", event.TaskSeq,
		"task_phase", event.Phase, "task_name", event.Name,
	}
	if event.ErrorCategory != "" {
		fields = append(fields, "error_category", event.ErrorCategory)
	}
	if event.ErrorMessage != "" {
		fields = append(fields, "error", event.ErrorMessage)
	}
	JLog(level, job, "task "+event.Status, fields...)
}

func EmitArtifact(job config.JobConfig, runID, storageKey, artifactPath string, sc *retention.Sidecar, data []byte) {
	EmitArtifactEvent(ArtifactEvent{RunID: runID, StorageKey: storageKey, ArtifactPath: artifactPath, Sidecar: sc, SidecarData: data, Status: "ok", Job: job})
}

func EmitArtifactEvent(event ArtifactEvent) {
	if artifactSink == nil || event.Sidecar == nil || len(event.SidecarData) == 0 {
		return
	}
	if event.Status == "" {
		event.Status = "ok"
	}
	artifactSink(event)
}

func (c *countingWriter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return len(p), nil
}
