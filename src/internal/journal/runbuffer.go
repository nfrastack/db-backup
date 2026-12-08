// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package journal

import (
	"context"
	"database/sql"
	"sync"
	"time"
)

type BufferedLog struct {
	OccurredAt time.Time
	Level      string
	Action     string
	Message    string
	Fields     map[string]string
}

const maxBufferedLogEntries = 2000
const maxBufferedLogRuns = 128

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
