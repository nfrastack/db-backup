// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package journal

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nfrastack/db-backup/internal/config"
)

type Config struct {
	Type     string
	StateDir string
	DSN      string
	ReadOnly bool
	Disabled bool
}

var ErrJournalDisabled = errors.New("journal is disabled")

type Dialect interface {
	Name() string
	Rebind(string) string
	Initialize(context.Context, *sql.DB) error
}

func Open(stateDir string) (*Store, error) {
	return OpenConfig(Config{Type: "sqlite", StateDir: stateDir})
}

func OpenConfig(cfg Config) (*Store, error) {
	if cfg.Disabled {
		return nil, ErrJournalDisabled
	}
	db, dialect, err := OpenDB(cfg)
	if err != nil {
		return nil, err
	}
	if err := dialect.Initialize(context.Background(), db); err != nil {
		db.Close()
		return nil, err
	}
	store := &Store{db: db, dialect: dialect, instanceID: resolveInstanceID(cfg)}
	if !cfg.ReadOnly {
		backfillInstanceID(context.Background(), store)
	}
	return store, nil
}

func resolveInstanceID(cfg Config) string {
	if cfg.StateDir == "" {
		return ""
	}
	if cfg.ReadOnly {
		// Never create state from a read-only open.
		return config.ReadInstanceID(cfg.StateDir)
	}
	id, err := config.EnsureInstanceID(cfg.StateDir)
	if err != nil {
		return ""
	}
	return id
}

func backfillInstanceID(ctx context.Context, s *Store) {
	if s.instanceID == "" {
		return
	}
	_, _ = s.db.ExecContext(ctx, rebind(s.dialect,
		`UPDATE run_events SET instance_id = (SELECT instance_id FROM runs WHERE runs.id = run_events.run_id) WHERE instance_id = ''`))
	for _, q := range []string{
		`UPDATE runs SET instance_id = ? WHERE instance_id = ''`,
		`UPDATE tool_events SET instance_id = ? WHERE instance_id = ''`,
		`UPDATE run_events SET instance_id = ? WHERE instance_id = ''`,
	} {
		_, _ = s.db.ExecContext(ctx, rebind(s.dialect, q), s.instanceID)
	}
}

func OpenDB(cfg Config) (*sql.DB, Dialect, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.Type)) {
	case "", "sqlite":
		return openSQLite(cfg)
	case "postgres", "postgresql":
		return nil, nil, fmt.Errorf("postgresql journal storage is not implemented yet")
	default:
		return nil, nil, fmt.Errorf("unsupported journal type %q", cfg.Type)
	}
}

func rebind(dialect Dialect, query string) string {
	if dialect == nil || dialect.Name() == "sqlite" {
		return query
	}
	var out strings.Builder
	index := 0
	for _, char := range query {
		if char == '?' {
			index++
			fmt.Fprintf(&out, "$%d", index)
			continue
		}
		out.WriteRune(char)
	}
	return out.String()
}

func Hash(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
