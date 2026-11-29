// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package retention

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/database"
	"github.com/nfrastack/db-backup/internal/storage"
)

const (
	FormatName     = "dbbackup.sidecar"
	SchemaVersion  = 3
	maxSidecarSize = 1 << 20
)

type Sidecar struct {
	Format          string            `json:"format"`
	SchemaVersion   int               `json:"schema_version"`
	Tool            *ToolMeta         `json:"tool"`
	Job             *JobMeta          `json:"job,omitempty"`
	Trigger         string            `json:"trigger,omitempty"`
	SessionID       string            `json:"session_id,omitempty"`
	RunID           string            `json:"run_id,omitempty"`
	Status          string            `json:"status,omitempty"`
	DurationMs      int64             `json:"duration_ms,omitempty"`
	RawSize         int64             `json:"raw_size,omitempty"`
	FileName        string            `json:"filename"`
	Strategy        string            `json:"strategy"`
	Protocol        string            `json:"protocol,omitempty"`
	SchemaOnly      bool              `json:"schema_only,omitempty"`
	Objects         map[string]bool   `json:"objects,omitempty"`
	Options         map[string]string `json:"options,omitempty"`
	ObjectsEngine   string            `json:"objects_engine,omitempty"`
	Tables          *TableMeta        `json:"tables,omitempty"`
	Notes           []string          `json:"notes,omitempty"`
	Base            string            `json:"base,omitempty"`
	Position        string            `json:"position,omitempty"`
	Type            string            `json:"type"`
	DB              string            `json:"db"`
	Host            string            `json:"host"`
	Server          *ServerMeta       `json:"server,omitempty"`
	Timestamp       string            `json:"timestamp"`
	Checksums       map[string]string `json:"checksums"`
	Size            int64             `json:"size"`
	Compress        string            `json:"compress,omitempty"`
	CompressLevel   int               `json:"compression_level,omitempty"`
	CompressThreads int               `json:"compression_threads,omitempty"`
	Rsyncable       bool              `json:"rsyncable,omitempty"`
	ChainDepth      int               `json:"chain_depth,omitempty"`
	Encryption      *EncryptionMeta   `json:"encryption,omitempty"`
}

type TableMeta struct {
	Include    []string `json:"include,omitempty"`
	Exclude    []string `json:"exclude,omitempty"`
	SchemaOnly []string `json:"schema_only,omitempty"`
}

type ToolMeta struct {
	Name     string `json:"name"`
	Edition  string `json:"edition,omitempty"`
	Hostname string `json:"hostname,omitempty"`
	Version  string `json:"version"`
}

type JobMeta struct {
	Name     string `json:"name"`
	Schedule string `json:"schedule,omitempty"`
}

type ServerMeta struct {
	Engine  string `json:"engine"`
	Version string `json:"version"`
	Arch    string `json:"arch,omitempty"`
}

type EncryptionMeta struct {
	Type       string   `json:"type"`
	Recipients []string `json:"recipients,omitempty"`
	Passphrase bool     `json:"passphrase,omitempty"`
	Key        string   `json:"key,omitempty"`
	Hash       string   `json:"hash,omitempty"`
}

var dumpFormatExts = []string{".sql", ".mongo", ".redis", ".influx", ".couch"}

func BuildFilename(dbType, dbName, host, strategy string) string {
	ts := TimestampString()
	dbTok, hostTok := defaultFilenameTokens(dbType, dbName, host)
	return joinNonEmpty("-", dbType, dbTok, hostTok, strategy, ts) + database.FormatExtension(dbType)
}

func defaultFilenameTokens(dbType, dbName, host string) (string, string) {
	if strings.EqualFold(dbType, "sqlite") || strings.EqualFold(dbType, "sqlite3") {
		effective := dbName
		if effective == "" {
			effective = host
		}
		if effective == "" {
			return "", ""
		}
		base := filepath.Base(effective)
		return strings.TrimSuffix(base, filepath.Ext(base)), ""
	}
	return dbName, host
}

func joinNonEmpty(sep string, parts ...string) string {
	kept := parts[:0]
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, sep)
}

func ParseTimestamp(filename string) (time.Time, bool) {
	base := strings.TrimSuffix(filename, ".gpg")
	base = strings.TrimSuffix(base, ".zst")
	base = strings.TrimSuffix(base, ".gz")
	base = strings.TrimSuffix(base, ".bz2")
	base = strings.TrimSuffix(base, ".xz")
	base = stripFormatExt(base)
	parts := strings.Split(base, "-")
	if len(parts) >= 2 {
		candidate := parts[len(parts)-2] + "-" + parts[len(parts)-1]
		if t, err := time.Parse("20060102-150405", candidate); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
func ReadSidecar(st storage.Storage, filename string) (*Sidecar, error) {
	name := SidecarName(filename)
	rc, size, err := st.Download(context.Background(), name)
	if err != nil {
		return nil, fmt.Errorf("download sidecar %s: %w", name, err)
	}
	defer rc.Close()
	if size > maxSidecarSize {
		return nil, fmt.Errorf("sidecar %s exceeds %d-byte limit", name, maxSidecarSize)
	}
	b, err := io.ReadAll(io.LimitReader(rc, maxSidecarSize+1))
	if err != nil {
		return nil, fmt.Errorf("read sidecar: %w", err)
	}
	if len(b) > maxSidecarSize {
		return nil, fmt.Errorf("sidecar %s exceeds %d-byte limit", name, maxSidecarSize)
	}
	var sc Sidecar
	if err := json.Unmarshal(b, &sc); err != nil {
		return nil, fmt.Errorf("parse sidecar: %w", err)
	}
	return &sc, nil
}
func SidecarName(filename string) string {
	return filename + ".json"
}

func StrategyFromFilename(filename string) string {

	base := filename
	for _, ext := range []string{".gpg", ".zst", ".gz", ".bz2", ".xz"} {
		base = strings.TrimSuffix(base, ext)
	}
	base = stripFormatExt(base)
	parts := strings.Split(base, "-")

	if len(parts) >= 4 {
		switch parts[len(parts)-3] {
		case "incr":
			return "incremental"
		case "diff":
			return "differential"
		case "full":
			return "full"
		}
	}
	return "full"
}

func StrategyMatches(filename, strategy string) bool {
	return StrategyFromFilename(filename) == strategy
}

func TimestampString() string {
	return time.Now().Format("20060102-150405")
}

func MarshalSidecar(sc *Sidecar) ([]byte, error) {
	data, err := json.MarshalIndent(sc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal sidecar: %w", err)
	}
	if len(data) > maxSidecarSize {
		return nil, fmt.Errorf("sidecar exceeds %d-byte limit", maxSidecarSize)
	}
	return data, nil
}

func WriteSidecarBytes(st storage.Storage, filename string, data []byte) error {
	if len(data) > maxSidecarSize {
		return fmt.Errorf("sidecar exceeds %d-byte limit", maxSidecarSize)
	}
	name := SidecarName(filename)
	_, err := st.Upload(context.Background(), name, bytes.NewReader(data))
	return err
}

func WriteSidecar(st storage.Storage, filename string, sc *Sidecar) error {
	data, err := MarshalSidecar(sc)
	if err != nil {
		return err
	}
	return WriteSidecarBytes(st, filename, data)
}

func stripFormatExt(s string) string {
	for _, ext := range dumpFormatExts {
		s = strings.TrimSuffix(s, ext)
	}
	return s
}
