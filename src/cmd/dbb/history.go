// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/journal"
	"github.com/nfrastack/db-backup/internal/log"
	"github.com/nfrastack/db-backup/internal/scheduler/runner"
)

type historyFilter = journal.HistoryFilter

func recordJournalArtifact(event runner.ArtifactEvent) {
	if event.Sidecar == nil || len(event.SidecarData) == 0 {
		return
	}
	store, err := journal.OpenConfig(globalJournalConfig)
	if err != nil {
		log.Warn("backup", "execution journal artifact open failed", "error", err.Error())
		return
	}
	defer store.Close()
	checksums, err := json.Marshal(event.Sidecar.Checksums)
	if err != nil {
		return
	}
	algorithm, compressed, uncompressed := "", "", ""
	for key, digest := range event.Sidecar.Checksums {
		switch {
		case strings.HasPrefix(key, "compressed_"):
			algorithm = strings.TrimPrefix(key, "compressed_")
			compressed = digest
		case strings.HasPrefix(key, "uncompressed_"):
			uncompressed = digest
		}
	}
	sum := sha256.Sum256(event.SidecarData)
	artifact := journal.Artifact{
		RunID: event.RunID, StorageKey: event.StorageKey, ArtifactPath: event.ArtifactPath,
		SidecarPath: event.ArtifactPath + ".json", SidecarSchemaVersion: event.Sidecar.SchemaVersion,
		SidecarHash: hex.EncodeToString(sum[:]), SidecarJSON: string(event.SidecarData),
		DatabaseName: event.Sidecar.DB, SourceHost: event.Sidecar.Host, Strategy: event.Sidecar.Strategy,
		BaseArtifact: event.Sidecar.Base, ChainDepth: event.Sidecar.ChainDepth,
		RawSize: event.Sidecar.RawSize, StoredSize: event.Sidecar.Size, Compression: event.Sidecar.Compress,
		ChecksumsJSON: string(checksums), ChecksumAlgorithm: algorithm,
		CompressedChecksum: compressed, UncompressedChecksum: uncompressed,
		DurationMS: event.Sidecar.DurationMs,
	}
	if event.Sidecar.Encryption != nil {
		artifact.EncryptionType = event.Sidecar.Encryption.Type
	}
	if event.Sidecar.Server != nil {
		artifact.ServerEngine = event.Sidecar.Server.Engine
		artifact.ServerVersion = event.Sidecar.Server.Version
		artifact.ServerArch = event.Sidecar.Server.Arch
	}
	if event.Sidecar.Tool != nil {
		artifact.ToolVersion = event.Sidecar.Tool.Version
		artifact.ToolEdition = event.Sidecar.Tool.Edition
	}
	if err := store.RecordArtifact(context.Background(), artifact); err != nil {
		log.Warn("backup", "execution journal artifact record failed", "error", err.Error())
	}
}

func cmdHistory(args []string) int {
	fs := flag.NewFlagSet("history", flag.ExitOnError)
	stateDir := fs.String("state-dir", globalJournalDir, "Journal state directory")
	jobName := fs.String("job", "", "Filter by job name")
	status := fs.String("status", "", "Filter by status (supporter)")
	since := fs.String("since", "", "Show runs queued within a duration, such as 24h or 168h (supporter)")
	limit := fs.Int("limit", 0, "Maximum runs to return")
	format := fs.String("format", "text", "Output format (text|json)")
	fs.Parse(args)
	if fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "ERROR: history: unexpected arguments")
		return 1
	}
	if *limit < 0 {
		fmt.Fprintln(os.Stderr, "ERROR: history: --limit cannot be negative")
		return 1
	}
	filter := historyFilter{JobName: *jobName, Status: *status, Limit: *limit}
	if *since != "" {
		duration, err := time.ParseDuration(*since)
		if err != nil || duration <= 0 {
			fmt.Fprintln(os.Stderr, "ERROR: history: --since must be a positive duration, such as 24h")
			return 1
		}
		filter.Since = time.Now().UTC().Add(-duration)
	}
	cfg := globalJournalConfig
	cfg.StateDir = *stateDir
	runs, err := journal.QueryHistory(context.Background(), cfg, filter)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: history: %v\n", err)
		return 1
	}
	if runs == nil {
		runs = []journal.Run{}
	}
	if *format == "json" {
		data, err := json.MarshalIndent(runs, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: history: %v\n", err)
			return 1
		}
		fmt.Println(string(data))
		return 0
	}
	if len(runs) == 0 {
		fmt.Fprintln(os.Stdout, "No job runs found")
		return 0
	}
	fmt.Fprintf(os.Stdout, "%-12s %-20s %-10s %-10s %-20s %-20s %s\n",
		"RUN ID", "JOB", "ENGINE", "STATUS", "QUEUED", "FINISHED", "ERROR")
	for _, run := range runs {
		finished := "-"
		if !run.FinishedAt.IsZero() {
			finished = run.FinishedAt.Format(time.RFC3339)
		}
		fmt.Fprintf(os.Stdout, "%-12s %-20s %-10s %-10s %-20s %-20s %s\n",
			run.ID, run.JobName, run.Engine, run.Status,
			run.QueuedAt.Format(time.RFC3339), finished, run.ErrorCategory)
	}
	return 0
}
