// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package common

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/license"
)

type OpResult struct {
	Operation string
	Status    string // OK, SKIP, ERROR
	Detail    string
	Duration  time.Duration
}

type MaintenanceCfg struct {
	Schedule    string
	Optimize    *bool
	Vacuum      *bool
	Reindex     *bool
	Analyze     *bool
	CheckTables *bool
	Compact     *bool
	MemoryPurge *bool
	// PostgreSQL PG19 maintenance (all optional, default off/zero = legacy behavior).
	VacuumSkipLocked       *bool
	VacuumTruncate         *bool
	VacuumParallel         *int
	VacuumBufferUsageLimit string
	VacuumCostDelayMs      *int
	VacuumCostLimit        *int
	VacuumSchemas          []string
	VacuumTables           []string
	VacuumExcludeTables    []string
	AnalyzeMode            string // "", "missing-stats-only", "staged" (post-restore)
	RepackTables           []string
	RepackConcurrently     *bool
	RepackDiskMargin       float64 // 0 = default 1.25
}

var opsTable = []struct {
	Flag    string
	Name    string
	Engines string
}{
	{"analyze", "ANALYZE", "mysql, mariadb, postgres"},
	{"check_tables", "CHECK TABLE / DBCC", "mysql, mariadb, mssql"},
	{"compact", "compact / reIndex", "mongo"},
	{"memory_purge", "MEMORY PURGE", "redis"},
	{"optimize", "OPTIMIZE TABLE", "mysql, mariadb"},
	{"reindex", "REINDEX", "postgres"},
	{"vacuum", "VACUUM", "postgres"},
	{"repack", "REPACK", "postgres"},
}

func Enabled(op string, cfg *MaintenanceCfg) bool {
	if op != "check_tables" && license.AllowMaintenance() != nil {
		return false
	}
	switch op {
	case "analyze":
		if cfg.Analyze != nil {
			return *cfg.Analyze
		}
		return true
	case "check_tables":
		if cfg.CheckTables != nil {
			return *cfg.CheckTables
		}
		return true
	case "compact":
		if cfg.Compact != nil {
			return *cfg.Compact
		}
		return true
	case "memory_purge":
		if cfg.MemoryPurge != nil {
			return *cfg.MemoryPurge
		}
		return true
	case "reindex":
		if cfg.Reindex != nil {
			return *cfg.Reindex
		}
		return true
	case "optimize":
		if cfg.Optimize != nil {
			return *cfg.Optimize
		}
		return true
	case "vacuum":
		if cfg.Vacuum != nil {
			return *cfg.Vacuum
		}
		return true
	case "repack":
		return len(cfg.RepackTables) > 0
	default:
		return false
	}
}
func FinishOp(r *OpResult, start *time.Time) OpResult {
	r.Duration = time.Since(*start)
	return *r
}

func ListOps() {
	fmt.Println("Available maintenance operations:")
	fmt.Println()
	for _, o := range opsTable {
		fmt.Printf("  --%-14s %-22s %s\n", o.Flag, o.Name, o.Engines)
	}
}
func StartOp(op string) (OpResult, *time.Time) {
	start := time.Now()
	return OpResult{Operation: op, Status: "OK"}, &start
}

// VacuumSafeRequested reports whether any production-safe VACUUM option or
// table/schema selector was set. When false the caller should run the legacy
// bare database-wide VACUUM for back-compat.
func VacuumSafeRequested(cfg *MaintenanceCfg) bool {
	if cfg == nil {
		return false
	}
	return cfg.VacuumSkipLocked != nil ||
		cfg.VacuumTruncate != nil ||
		cfg.VacuumParallel != nil ||
		cfg.VacuumBufferUsageLimit != "" ||
		cfg.VacuumCostDelayMs != nil ||
		cfg.VacuumCostLimit != nil ||
		len(cfg.VacuumSchemas) > 0 ||
		len(cfg.VacuumTables) > 0 ||
		len(cfg.VacuumExcludeTables) > 0
}

// QuoteIdent quotes a single SQL identifier with double quotes.
func QuoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// QuoteTable quotes a possibly schema-qualified table name.
func QuoteTable(t string) string {
	parts := strings.Split(t, ".")
	q := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		q = append(q, QuoteIdent(p))
	}
	if len(q) == 0 {
		return QuoteIdent(t)
	}
	return strings.Join(q, ".")
}

// ValidBufferUsageLimit reports whether s looks like a PG memory size
// (e.g. 256MB, 1GB). The value is passed through as a quoted literal.
func ValidBufferUsageLimit(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	upper := strings.ToUpper(s)
	num := strings.TrimRight(upper, "KMBG ")
	num = strings.TrimSpace(num)
	if num == "" {
		return false
	}
	if _, err := strconv.ParseFloat(num, 64); err != nil {
		return false
	}
	suffix := strings.TrimSpace(upper[len(num):])
	switch suffix {
	case "", "B", "KB", "MB", "GB":
		return true
	}
	return false
}

// BuildVacuumSQL renders the PG19 production-safe VACUUM statement for
// explicit targets. An empty targets slice means database-wide.
// Callers must version-gate: this syntax requires PostgreSQL 19+.
func BuildVacuumSQL(cfg *MaintenanceCfg, targets []string) (string, error) {
	skipLocked := true
	if cfg != nil && cfg.VacuumSkipLocked != nil {
		skipLocked = *cfg.VacuumSkipLocked
	}
	truncate := false
	if cfg != nil && cfg.VacuumTruncate != nil {
		truncate = *cfg.VacuumTruncate
	}
	opts := []string{}
	if skipLocked {
		opts = append(opts, "SKIP_LOCKED TRUE")
	} else {
		opts = append(opts, "SKIP_LOCKED FALSE")
	}
	if truncate {
		opts = append(opts, "TRUNCATE TRUE")
	} else {
		opts = append(opts, "TRUNCATE FALSE")
	}
	if cfg != nil && cfg.VacuumParallel != nil {
		if *cfg.VacuumParallel < 0 {
			return "", fmt.Errorf("vacuum_parallel must be >= 0")
		}
		opts = append(opts, fmt.Sprintf("PARALLEL %d", *cfg.VacuumParallel))
	}
	if cfg != nil && cfg.VacuumBufferUsageLimit != "" {
		if !ValidBufferUsageLimit(cfg.VacuumBufferUsageLimit) {
			return "", fmt.Errorf("invalid vacuum_buffer_usage_limit %q (want e.g. 256MB)", cfg.VacuumBufferUsageLimit)
		}
		lit := strings.ReplaceAll(strings.TrimSpace(cfg.VacuumBufferUsageLimit), "'", "''")
		opts = append(opts, fmt.Sprintf("BUFFER_USAGE_LIMIT '%s'", lit))
	}
	stmt := "VACUUM (" + strings.Join(opts, ", ") + ")"
	if len(targets) > 0 {
		q := make([]string, 0, len(targets))
		for _, t := range targets {
			q = append(q, QuoteTable(t))
		}
		stmt += " " + strings.Join(q, ", ")
	}
	return stmt, nil
}

// PlanMaintenance renders offline dry-run plan lines from cfg alone
// (no database connection needed). Version checks happen at runtime.
func PlanMaintenance(cfg *MaintenanceCfg) []string {
	var lines []string
	if cfg == nil {
		return []string{"no maintenance profile"}
	}
	if Enabled("vacuum", cfg) {
		if VacuumSafeRequested(cfg) {
			sql, err := BuildVacuumSQL(cfg, cfg.VacuumTables)
			if err != nil {
				lines = append(lines, "VACUUM: invalid: "+err.Error())
			} else {
				lines = append(lines, "VACUUM (PG19 safe): "+sql)
			}
			if len(cfg.VacuumSchemas) > 0 {
				lines = append(lines, "  schemas expanded at runtime: "+strings.Join(cfg.VacuumSchemas, ", "))
			}
			if len(cfg.VacuumExcludeTables) > 0 {
				lines = append(lines, "  excluded: "+strings.Join(cfg.VacuumExcludeTables, ", "))
			}
			if cfg.VacuumCostDelayMs != nil || cfg.VacuumCostLimit != nil {
				lines = append(lines, "  session throttle via SET vacuum_cost_delay/vacuum_cost_limit")
			}
			lines = append(lines, "  requires PostgreSQL 19+ (version-gated at runtime)")
		} else {
			lines = append(lines, "VACUUM (legacy database-wide)")
		}
	}
	if Enabled("analyze", cfg) {
		mode := strings.ToLower(strings.TrimSpace(cfg.AnalyzeMode))
		switch mode {
		case "", "default":
			lines = append(lines, "ANALYZE (database-wide)")
		case "missing-stats-only":
			lines = append(lines, "ANALYZE missing-stats-only (tables without statistics)")
		case "staged", "in-stages", "analyze-in-stages":
			lines = append(lines, "ANALYZE staged post-restore (3 passes, session statistics target)")
		default:
			lines = append(lines, "ANALYZE: unknown analyze_mode "+strconv.Quote(cfg.AnalyzeMode))
		}
	}
	if Enabled("reindex", cfg) {
		lines = append(lines, "REINDEX DATABASE CONCURRENTLY")
	}
	if Enabled("repack", cfg) {
		for _, t := range cfg.RepackTables {
			lines = append(lines, "REPACK "+QuoteTable(t)+" (PG19+, preflight-gated, default CONCURRENTLY)")
		}
	}
	if len(lines) == 0 {
		lines = append(lines, "no maintenance operations enabled")
	}
	return lines
}
