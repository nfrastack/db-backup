// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: LicenseRef-NSLv1
//
// This file is part of the Supported (Supporter) edition of db-backup and is
// licensed under the Nfrastack Supporter License v1 (NSLv1).
// It is excluded from the Community build. !community.

//go:build !community

package postgres

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/database/common"
	pgcore "github.com/nfrastack/db-backup/internal/database/engine/postgres"
	"github.com/nfrastack/db-backup/internal/database/registry"
)

func init() {
	registry.RegisterMaintain(registry.MaintainSpec{Engine: "postgres", Run: maintain})
}

const pg19VersionNum = 190000

var systemSchemas = map[string]bool{
	"pg_catalog":         true,
	"information_schema": true,
	"pg_toast":           true,
}

func maintain(host string, port int, user, pass, dbName, authSource string, cfg *common.MaintenanceCfg, tlsCfg *config.TLSConfig) ([]common.OpResult, error) {
	firstDB := common.FirstDBName(dbName)
	if firstDB == "" {
		firstDB = "postgres"
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, pgcore.ConnStr(user, pass, host, port, firstDB, tlsCfg))
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	defer conn.Close(ctx)

	verNum, verStr := serverVersion(ctx, conn)
	pg19 := verNum >= pg19VersionNum

	var results []common.OpResult

	if common.Enabled("vacuum", cfg) {
		r, start := common.StartOp("VACUUM")
		runVacuum(ctx, conn, cfg, pg19, verStr, &r)
		results = append(results, common.FinishOp(&r, start))
	}

	if common.Enabled("analyze", cfg) {
		r, start := common.StartOp("ANALYZE")
		runAnalyze(ctx, conn, cfg, &r)
		results = append(results, common.FinishOp(&r, start))
	}

	if common.Enabled("reindex", cfg) {
		r, start := common.StartOp("REINDEX")
		if _, err := conn.Exec(ctx, "REINDEX DATABASE CONCURRENTLY "+pgx.Identifier{firstDB}.Sanitize()); err != nil {
			r.Status = "ERROR"
			r.Detail = err.Error()
		} else {
			r.Detail = "completed"
		}
		results = append(results, common.FinishOp(&r, start))
	}

	if common.Enabled("repack", cfg) {
		for _, tbl := range cfg.RepackTables {
			r, start := common.StartOp("REPACK " + tbl)
			runRepackOne(ctx, conn, tbl, cfg, pg19, &r)
			results = append(results, common.FinishOp(&r, start))
		}
	}

	return results, nil
}

// serverVersion returns server_version_num and server_version. On failure it
// returns 0/"unknown" so callers fall back to legacy behavior.
func serverVersion(ctx context.Context, conn *pgx.Conn) (int, string) {
	var numStr, verStr string
	if err := conn.QueryRow(ctx, "SHOW server_version_num").Scan(&numStr); err != nil {
		return 0, "unknown"
	}
	if err := conn.QueryRow(ctx, "SHOW server_version").Scan(&verStr); err != nil {
		verStr = "unknown"
	}
	n, err := strconv.Atoi(strings.TrimSpace(numStr))
	if err != nil {
		return 0, verStr
	}
	return n, verStr
}

// splitTable splits "schema.table" or "table" (default schema public).
func splitTable(t string) (string, string) {
	t = strings.TrimSpace(t)
	if i := strings.LastIndex(t, "."); i >= 0 {
		schema := strings.TrimSpace(t[:i])
		name := strings.TrimSpace(t[i+1:])
		if schema == "" {
			schema = "public"
		}
		return schema, name
	}
	return "public", t
}

func isSystemTable(schema, name string) bool {
	if systemSchemas[strings.ToLower(schema)] {
		return true
	}
	return strings.HasPrefix(strings.ToLower(name), "pg_")
}

// resolveVacuumTargets expands schema selectors to explicit table lists and
// applies excludes. Empty selectors means database-wide (nil targets).
func resolveVacuumTargets(ctx context.Context, conn *pgx.Conn, cfg *common.MaintenanceCfg) (targets []string, skipped []string, err error) {
	excluded := map[string]bool{}
	for _, e := range cfg.VacuumExcludeTables {
		s, n := splitTable(e)
		excluded[strings.ToLower(s+"."+n)] = true
		// Also match bare-name form.
		excluded[strings.ToLower(n)] = true
	}
	skip := func(qualified, bare string) bool {
		if excluded[strings.ToLower(qualified)] || excluded[strings.ToLower(bare)] {
			skipped = append(skipped, qualified)
			return true
		}
		return false
	}

	if len(cfg.VacuumTables) > 0 {
		for _, t := range cfg.VacuumTables {
			s, n := splitTable(t)
			q := s + "." + n
			if isSystemTable(s, n) {
				skipped = append(skipped, q+" (system)")
				continue
			}
			if skip(q, n) {
				continue
			}
			targets = append(targets, q)
		}
		return targets, skipped, nil
	}

	if len(cfg.VacuumSchemas) == 0 {
		return nil, nil, nil // database-wide
	}
	rows, err := conn.Query(ctx, `SELECT schemaname, tablename FROM pg_tables WHERE schemaname = ANY($1)`, cfg.VacuumSchemas)
	if err != nil {
		return nil, nil, fmt.Errorf("expand schemas: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var schema, name string
		if err := rows.Scan(&schema, &name); err != nil {
			return nil, nil, err
		}
		q := schema + "." + name
		if isSystemTable(schema, name) {
			skipped = append(skipped, q+" (system)")
			continue
		}
		if skip(q, name) {
			continue
		}
		targets = append(targets, q)
	}
	return targets, skipped, rows.Err()
}

func runVacuum(ctx context.Context, conn *pgx.Conn, cfg *common.MaintenanceCfg, pg19 bool, verStr string, r *common.OpResult) {
	if !common.VacuumSafeRequested(cfg) {
		if _, err := conn.Exec(ctx, "VACUUM"); err != nil {
			r.Status = "ERROR"
			r.Detail = err.Error()
		} else {
			r.Detail = "completed"
		}
		return
	}
	if !pg19 {
		r.Status = "SKIP"
		r.Detail = fmt.Sprintf("safe VACUUM options require PostgreSQL 19+ (server %s); nothing ran", verStr)
		return
	}
	targets, skipped, err := resolveVacuumTargets(ctx, conn, cfg)
	if err != nil {
		r.Status = "ERROR"
		r.Detail = err.Error()
		return
	}
	if len(cfg.VacuumSchemas) > 0 && len(targets) == 0 && len(skipped) == 0 {
		r.Status = "SKIP"
		r.Detail = "no user tables found in vacuum_schemas"
		return
	}
	sql, err := common.BuildVacuumSQL(cfg, targets)
	if err != nil {
		r.Status = "ERROR"
		r.Detail = err.Error()
		return
	}
	// Session-level throttle only; never touches server-wide settings.
	if cfg.VacuumCostDelayMs != nil {
		if *cfg.VacuumCostDelayMs < 0 {
			r.Status = "ERROR"
			r.Detail = "vacuum_cost_delay_ms must be >= 0"
			return
		}
		if _, err := conn.Exec(ctx, fmt.Sprintf("SET vacuum_cost_delay = %d", *cfg.VacuumCostDelayMs)); err != nil {
			r.Status = "ERROR"
			r.Detail = fmt.Sprintf("set vacuum_cost_delay: %v", err)
			return
		}
	}
	if cfg.VacuumCostLimit != nil {
		if *cfg.VacuumCostLimit < 1 {
			r.Status = "ERROR"
			r.Detail = "vacuum_cost_limit must be >= 1"
			return
		}
		if _, err := conn.Exec(ctx, fmt.Sprintf("SET vacuum_cost_limit = %d", *cfg.VacuumCostLimit)); err != nil {
			r.Status = "ERROR"
			r.Detail = fmt.Sprintf("set vacuum_cost_limit: %v", err)
			return
		}
	}
	if _, err := conn.Exec(ctx, sql); err != nil {
		r.Status = "ERROR"
		r.Detail = err.Error()
		return
	}
	switch {
	case len(targets) > 0 && len(skipped) > 0:
		r.Detail = fmt.Sprintf("completed: %d tables, skipped %d (%s)", len(targets), len(skipped), strings.Join(skipped, ", "))
	case len(targets) > 0:
		r.Detail = fmt.Sprintf("completed: %d tables", len(targets))
	case len(skipped) > 0:
		r.Detail = fmt.Sprintf("completed database-wide, skipped %d (%s)", len(skipped), strings.Join(skipped, ", "))
	default:
		r.Detail = "completed database-wide"
	}
}

func runAnalyze(ctx context.Context, conn *pgx.Conn, cfg *common.MaintenanceCfg, r *common.OpResult) {
	mode := strings.ToLower(strings.TrimSpace(cfg.AnalyzeMode))
	switch mode {
	case "", "default":
		if _, err := conn.Exec(ctx, "ANALYZE"); err != nil {
			r.Status = "ERROR"
			r.Detail = err.Error()
		} else {
			r.Detail = "completed"
		}
	case "missing-stats-only":
		rows, err := conn.Query(ctx, `SELECT schemaname || '.' || relname FROM pg_stat_user_tables WHERE last_analyze IS NULL AND last_autoanalyze IS NULL`)
		if err != nil {
			r.Status = "ERROR"
			r.Detail = err.Error()
			return
		}
		var tables []string
		for rows.Next() {
			var t string
			if err := rows.Scan(&t); err != nil {
				rows.Close()
				r.Status = "ERROR"
				r.Detail = err.Error()
				return
			}
			tables = append(tables, t)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			r.Status = "ERROR"
			r.Detail = err.Error()
			return
		}
		if len(tables) == 0 {
			r.Status = "SKIP"
			r.Detail = "all user tables already have statistics"
			return
		}
		q := make([]string, 0, len(tables))
		for _, t := range tables {
			q = append(q, common.QuoteTable(t))
		}
		if _, err := conn.Exec(ctx, "ANALYZE "+strings.Join(q, ", ")); err != nil {
			r.Status = "ERROR"
			r.Detail = err.Error()
		} else {
			r.Detail = fmt.Sprintf("completed: %d tables missing statistics", len(tables))
		}
	case "staged", "in-stages", "analyze-in-stages":
		// Post-restore profile: three ANALYZE passes with increasing session
		// statistics target. SET LOCAL keeps it transaction-scoped.
		tx, err := conn.Begin(ctx)
		if err != nil {
			r.Status = "ERROR"
			r.Detail = err.Error()
			return
		}
		defer tx.Rollback(ctx)
		for _, target := range []int{1, 10, 100} {
			if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL default_statistics_target = %d", target)); err != nil {
				r.Status = "ERROR"
				r.Detail = fmt.Sprintf("set statistics target: %v", err)
				return
			}
			if _, err := tx.Exec(ctx, "ANALYZE"); err != nil {
				r.Status = "ERROR"
				r.Detail = err.Error()
				return
			}
		}
		if err := tx.Commit(ctx); err != nil {
			r.Status = "ERROR"
			r.Detail = err.Error()
			return
		}
		r.Detail = "completed staged post-restore analyze (targets 1/10/100)"
	default:
		r.Status = "ERROR"
		r.Detail = fmt.Sprintf("unknown analyze_mode %q (want missing-stats-only or staged)", cfg.AnalyzeMode)
	}
}

func runRepackOne(ctx context.Context, conn *pgx.Conn, tbl string, cfg *common.MaintenanceCfg, pg19 bool, r *common.OpResult) {
	schema, name := splitTable(tbl)
	qualified := schema + "." + name
	if isSystemTable(schema, name) {
		r.Status = "SKIP"
		r.Detail = fmt.Sprintf("%s: system catalogs are not repack targets", qualified)
		return
	}
	if !pg19 {
		r.Status = "SKIP"
		r.Detail = fmt.Sprintf("%s: REPACK requires PostgreSQL 19+", qualified)
		return
	}
	concurrently := true
	if cfg.RepackConcurrently != nil {
		concurrently = *cfg.RepackConcurrently
	}

	var relkind, persistence string
	err := conn.QueryRow(ctx, `SELECT c.relkind, c.relpersistence FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relname = $2`, schema, name).Scan(&relkind, &persistence)
	if err != nil {
		r.Status = "SKIP"
		r.Detail = fmt.Sprintf("%s: not found or not visible (%v)", qualified, err)
		return
	}
	switch relkind {
	case "r": // ordinary heap table, eligible
	case "p":
		r.Status = "SKIP"
		r.Detail = fmt.Sprintf("%s: partitioned tables are not eligible for REPACK", qualified)
		return
	case "m":
		r.Status = "SKIP"
		r.Detail = fmt.Sprintf("%s: materialized views are not eligible for REPACK", qualified)
		return
	default:
		r.Status = "SKIP"
		r.Detail = fmt.Sprintf("%s: relkind %q is not eligible for REPACK", qualified, relkind)
		return
	}
	if persistence == "u" {
		r.Status = "SKIP"
		r.Detail = fmt.Sprintf("%s: UNLOGGED tables are not eligible for REPACK", qualified)
		return
	}
	if concurrently {
		var hasIdentity bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_index WHERE indrelid = ($1 || '.' || $2)::regclass AND (indisprimary OR indisreplident))`, schema, name).Scan(&hasIdentity); err != nil || !hasIdentity {
			r.Status = "SKIP"
			r.Detail = fmt.Sprintf("%s: CONCURRENTLY requires a primary key or replica identity index", qualified)
			return
		}
	}
	var invalidIdx int64
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM pg_index WHERE indrelid = ($1 || '.' || $2)::regclass AND NOT indisvalid`, schema, name).Scan(&invalidIdx); err == nil && invalidIdx > 0 {
		r.Status = "SKIP"
		r.Detail = fmt.Sprintf("%s: %d invalid indexes - rebuild them before REPACK", qualified, invalidIdx)
		return
	}
	margin := cfg.RepackDiskMargin
	if margin < 1 {
		margin = 1.25
	}
	var totalBytes int64
	sizeNote := ""
	if err := conn.QueryRow(ctx, `SELECT pg_total_relation_size(($1 || '.' || $2)::regclass)`, schema, name).Scan(&totalBytes); err == nil {
		needMB := float64(totalBytes) * margin / 1048576
		sizeNote = fmt.Sprintf("; table+indexes %.1f MB, ensure >= %.1f MB free (margin %.2f)", float64(totalBytes)/1048576, needMB, margin)
	}

	stmt := "REPACK " + common.QuoteTable(qualified)
	if concurrently {
		stmt = "REPACK (CONCURRENTLY) " + common.QuoteTable(qualified)
	}
	if _, err := conn.Exec(ctx, stmt); err != nil {
		r.Status = "ERROR"
		r.Detail = fmt.Sprintf("%s: %v", qualified, err)
		return
	}
	r.Detail = qualified + ": repacked"
	if !concurrently {
		r.Detail += " (non-concurrent: took exclusive lock)"
	}
	r.Detail += sizeNote + "; progress visible in pg_stat_progress_repack while running"
}
