// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package notification

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/journal"
)

var operationAliases = map[string]string{
	"backup":      "backup",
	"dump":        "backup",
	"restore":     "restore",
	"maintenance": "maintenance",
	"maintain":    "maintenance",
	"verify":      "verify",
	"prune":       "prune",
	"archive":     "archive",
}

func communityEventAllowed(eventType string) bool {
	if strings.HasPrefix(eventType, "run.") {
		return true
	}
	op, _, _ := strings.Cut(eventType, ".")
	if op == "backup" {
		return false
	}
	_, known := operationAliases[op]
	return known
}

func OperationEventType(op, status string) string {
	if op == "backup" {
		return "run." + status
	}
	return op + "." + status
}

func expandEventName(name string) []string {
	normalized := strings.ToLower(strings.TrimSpace(name))
	switch normalized {
	case "pass":
		return []string{journal.EventRunSucceeded}
	case "fail":
		return []string{journal.EventRunFailed}
	case "started":
		return []string{journal.EventRunStarted}
	}
	op, suffix, _ := strings.Cut(normalized, "-")
	canonical, known := operationAliases[op]
	if !known {
		return []string{normalized}
	}
	switch suffix {
	case "":
		return []string{OperationEventType(canonical, "succeeded"), OperationEventType(canonical, "failed")}
	case "pass", "succeeded":
		return []string{OperationEventType(canonical, "succeeded")}
	case "fail", "failed":
		return []string{OperationEventType(canonical, "failed")}
	case "started", "start":
		return []string{OperationEventType(canonical, "started")}
	}
	return []string{normalized}
}

type OperationEvent struct {
	Op       string
	Status   string
	RunID    string
	JobName  string
	Engine   string
	Message  string
	Duration time.Duration
	Bytes    int64
	Checksum string
}

func EmitOperation(ctx context.Context, journalCfg journal.Config, profile *config.NotificationConfig, op OperationEvent) error {
	if profile == nil || strings.TrimSpace(op.Op) == "" {
		return nil
	}
	status := strings.ToLower(strings.TrimSpace(op.Status))
	payload := map[string]any{"operation": op.Op}
	if op.Engine != "" {
		payload["engine"] = op.Engine
	}
	if op.Message != "" {
		payload["message"] = op.Message
	}
	if op.Duration > 0 {
		payload["duration"] = formatRunDuration(op.Duration)
		payload["duration_secs"] = int64(op.Duration / time.Second)
	}
	if op.Bytes > 0 {
		payload["size_bytes"] = op.Bytes
	}
	if op.Checksum != "" {
		payload["checksum"] = op.Checksum
	}
	jobName := strings.TrimSpace(op.JobName)
	if jobName == "" {
		jobName = "(manual)"
	}
	severity := "info"
	if status == "failed" {
		severity = "error"
	}
	event := journal.NotificationEvent{
		Key:        "op:" + op.Op + ":" + status + ":" + strconv.FormatInt(time.Now().UnixNano(), 10),
		RunID:      op.RunID,
		Type:       OperationEventType(op.Op, status),
		Severity:   severity,
		JobName:    jobName,
		Status:     status,
		Payload:    payload,
		OccurredAt: time.Now().UTC(),
	}
	if err := emit(ctx, journalCfg, profile, event, false); err != nil {
		return fmt.Errorf("emit %s %s notification: %w", op.Op, status, err)
	}
	return nil
}
