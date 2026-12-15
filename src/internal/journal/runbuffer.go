// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/nfrastack/db-backup/internal/log"
)

type BufferedLog struct {
	OccurredAt time.Time
	Level      string
	Action     string
	Message    string
	Fields     map[string]string
}

const maxBufferedLogEntries = 10000
const maxBufferedLogRuns = 64

const DefaultTraceRetention = 72 * time.Hour

var traceRetention = DefaultTraceRetention
var traceRetentionMu sync.RWMutex

func SetTraceRetention(d time.Duration) {
	traceRetentionMu.Lock()
	defer traceRetentionMu.Unlock()
	traceRetention = d
}

func traceRetentionCutoff() (time.Time, bool) {
	traceRetentionMu.RLock()
	defer traceRetentionMu.RUnlock()
	if traceRetention <= 0 {
		return time.Time{}, false
	}
	return time.Now().UTC().Add(-traceRetention), true
}

var historyRetention time.Duration
var historyRetentionMu sync.RWMutex

func SetHistoryRetention(d time.Duration) {
	historyRetentionMu.Lock()
	defer historyRetentionMu.Unlock()
	historyRetention = d
}

func historyRetentionCutoff() (time.Time, bool) {
	historyRetentionMu.RLock()
	defer historyRetentionMu.RUnlock()
	if historyRetention <= 0 {
		return time.Time{}, false
	}
	return time.Now().UTC().Add(-historyRetention), true
}

var runLogMu sync.Mutex
var runLogBuf = make(map[string][]BufferedLog)
var runLogOrder []string

func BufferRunLog(runID string, e BufferedLog) {
	if runID == "" {
		return
	}
	if e.OccurredAt.IsZero() {
		e.OccurredAt = time.Now().UTC()
	}
	runLogMu.Lock()
	defer runLogMu.Unlock()
	if _, ok := runLogBuf[runID]; !ok {
		if len(runLogBuf) >= maxBufferedLogRuns {
			oldest := runLogOrder[0]
			runLogOrder = runLogOrder[1:]
			delete(runLogBuf, oldest)
		}
		runLogOrder = append(runLogOrder, runID)
	}
	buf := append(runLogBuf[runID], e)
	if len(buf) > maxBufferedLogEntries {
		leftover := len(buf) - maxBufferedLogEntries
		buf = append([]BufferedLog(nil), buf[leftover:]...)
	}
	runLogBuf[runID] = buf
}

func takeBufferedLogs(runID string) []BufferedLog {
	runLogMu.Lock()
	defer runLogMu.Unlock()
	buf := runLogBuf[runID]
	delete(runLogBuf, runID)
	for i, id := range runLogOrder {
		if id == runID {
			runLogOrder = append(runLogOrder[:i], runLogOrder[i+1:]...)
			break
		}
	}
	return buf
}

var prunableLogLevels = map[string]bool{"trace": true, "debug": true, "info": true}

func pruneOldLogEvents(ctx context.Context, db *sql.DB, dialect Dialect) {
	cutoff, ok := traceRetentionCutoff()
	if !ok {
		return
	}
	rows, err := db.QueryContext(ctx, rebind(dialect, `SELECT run_id, sequence, payload_json FROM run_events WHERE type = 'log' AND occurred_at_ns < ? ORDER BY sequence LIMIT 5000`), cutoff.UTC().UnixNano())
	if err != nil {
		return
	}
	byRun := make(map[string][]any)
	for rows.Next() {
		var runID string
		var sequence int64
		var payload string
		if err := rows.Scan(&runID, &sequence, &payload); err != nil {
			continue
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
			continue
		}
		level, _ := decoded["level"].(string)
		if prunableLogLevels[strings.ToLower(level)] {
			byRun[runID] = append(byRun[runID], sequence)
		}
	}
	rows.Close()
	dropped := 0
	for runID, drop := range byRun {
		placeholders := make([]string, len(drop))
		for i := range drop {
			placeholders[i] = "?"
		}
		args := append([]any{runID}, drop...)
		res, _ := db.ExecContext(ctx, rebind(dialect, `DELETE FROM run_events WHERE run_id = ? AND sequence IN (`+strings.Join(placeholders, ",")+`)`), args...)
		if res != nil {
			if n, err := res.RowsAffected(); err == nil {
				dropped += int(n)
			}
		}
	}
	if dropped > 0 {
		log.Debug("journal", "pruned old log events", "events", dropped)
	}
}

func pruneOldRuns(ctx context.Context, db *sql.DB, dialect Dialect) {
	cutoff, ok := historyRetentionCutoff()
	if !ok {
		return
	}
	rows, err := db.QueryContext(ctx, rebind(dialect, `SELECT id FROM runs WHERE finished_at_ns IS NOT NULL AND finished_at_ns < ? ORDER BY finished_at_ns LIMIT 500`), cutoff.UTC().UnixNano())
	if err != nil {
		return
	}
	var ids []any
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			continue
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) > 0 {
		log.Debug("journal", "pruning old runs", "runs", len(ids))
	}
	for _, id := range ids {
		for _, table := range []string{"run_events", "run_tasks", "run_artifacts"} {
			if _, err := db.ExecContext(ctx, rebind(dialect, "DELETE FROM "+table+" WHERE run_id = ?"), id); err != nil {
				break
			}
		}
		_, _ = db.ExecContext(ctx, rebind(dialect, `DELETE FROM runs WHERE id = ?`), id)
	}
}

func flushBufferedLogsTx(ctx context.Context, tx *sql.Tx, dialect Dialect, runID string) error {
	for _, e := range takeBufferedLogs(runID) {
		payload, err := encodePayload(map[string]any{
			"level":   e.Level,
			"action":  e.Action,
			"message": e.Message,
			"fields":  e.Fields,
		})
		if err != nil {
			payload, err = encodePayload(map[string]any{
				"level":   e.Level,
				"action":  e.Action,
				"message": e.Message,
			})
			if err != nil {
				continue
			}
		}
		if err := appendEventTx(ctx, tx, dialect, runID, "log", "logger", e.OccurredAt, payload); err != nil {
			return err
		}
	}
	return nil
}
