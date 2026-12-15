// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: LicenseRef-NSLv1

// This file is part of the Supported (Supporter) edition of db-backup and is
// licensed under the Nfrastack Supporter License v1 (NSLv1).
// It is excluded from the Community build. !community.

//go:build !community

package license

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/nfrastack/db-backup/internal/config"
	"github.com/nfrastack/db-backup/internal/license"
	"github.com/nfrastack/db-backup/internal/log"
)

type RefreshOutcome int

const (
	RefreshSkipped RefreshOutcome = iota
	RefreshRefreshed
	RefreshUnchanged
	RefreshManual
	RefreshRevoked
	RefreshFailed
)

func (o RefreshOutcome) String() string {
	switch o {
	case RefreshRefreshed:
		return "refreshed"
	case RefreshUnchanged:
		return "unchanged"
	case RefreshManual:
		return "manual-action-needed"
	case RefreshRevoked:
		return "revoked"
	case RefreshFailed:
		return "failed"
	default:
		return "skipped"
	}
}

type refreshResponse struct {
	OK        bool   `json:"ok"`
	LicenseID string `json:"license_id"`
	Artifact  string `json:"artifact"`
	ExpiresAt string `json:"expires_at"`
	Revoked   bool   `json:"revoked"`
	Tier      string `json:"tier"`
}

type refreshGate struct {
	LicenseID string `json:"license_id"`
	CheckedAt string `json:"checked_at"`
}

func refreshGatePath() string {
	if license.StateDir() == "" {
		return ""
	}
	return filepath.Join(license.StateDir(), "license-refresh.json")
}

func refreshDue(licenseID string, force bool) bool {
	if force {
		return true
	}
	p := refreshGatePath()
	if p == "" {
		return true
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return true
	}
	var g refreshGate
	if json.Unmarshal(b, &g) != nil {
		return true
	}
	if g.LicenseID != licenseID {
		return true
	}
	t, err := time.Parse(time.RFC3339, g.CheckedAt)
	if err != nil {
		return true
	}
	return time.Since(t) >= 24*time.Hour
}

// warnGatePath tracks the last expiring-soon warning so a monthly renewal
// produces one line per day instead of one per hour for the whole window.
func warnGatePath() string {
	if license.StateDir() == "" {
		return ""
	}
	return filepath.Join(license.StateDir(), "license-warn.json")
}

func warnDue(licenseID string) bool {
	p := warnGatePath()
	if p == "" || licenseID == "" {
		return true
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return true
	}
	var g refreshGate
	if json.Unmarshal(b, &g) != nil {
		return true
	}
	if g.LicenseID != licenseID {
		return true
	}
	t, err := time.Parse(time.RFC3339, g.CheckedAt)
	if err != nil {
		return true
	}
	return time.Since(t) >= 24*time.Hour
}

func markWarned(licenseID string) {
	p := warnGatePath()
	if p == "" || licenseID == "" {
		return
	}
	b, err := json.Marshal(refreshGate{
		LicenseID: licenseID,
		CheckedAt: time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, p)
}

func markRefreshChecked(licenseID string) {
	p := refreshGatePath()
	if p == "" || licenseID == "" {
		return
	}
	b, err := json.Marshal(refreshGate{
		LicenseID: licenseID,
		CheckedAt: time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, p)
}

func refreshServerURL(configPaths []string) string {
	if cfg, err := config.LoadStartupConfig(configPaths...); err == nil && cfg != nil && cfg.Stats != nil && cfg.Stats.ServerURL != "" {
		return cfg.Stats.ServerURL
	}
	return defaultIngestURL()
}

func fetchLatestArtifact(ctx context.Context, serverURL, licenseID string) (*refreshResponse, error) {
	base := serverURL
	if base == "" {
		base = defaultIngestURL()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/licenses/refresh?license="+url.QueryEscape(licenseID), nil)
	if err != nil {
		return nil, fmt.Errorf("license refresh request: %w", err)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("license refresh: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("reading refresh response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("server responded %d", resp.StatusCode)
	}
	var out refreshResponse
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("decoding refresh response: %w", err)
	}
	if !out.OK {
		return nil, fmt.Errorf("server refused refresh")
	}
	return &out, nil
}

func autoRefreshEnabled(configPaths []string) bool {
	if cfg, err := config.LoadLicenseConfig(configPaths...); err == nil && cfg != nil && cfg.AutoRefresh != nil {
		return *cfg.AutoRefresh
	}
	return true
}

func TryAutoRefresh(configPaths []string, warnDays int, force bool) RefreshOutcome {
	lic, err := license.Installed()
	if err != nil || lic == nil || lic.LicenseID == "" {
		return RefreshSkipped
	}
	// Trials never renew server-side; refreshing one is a pointless call.
	if lic.LicenseClass == "trial" {
		return RefreshSkipped
	}
	if !autoRefreshEnabled(configPaths) {
		return RefreshSkipped
	}
	if d := license.DaysRemaining(); !force && d > warnDays {
		return RefreshSkipped
	}
	if !refreshDue(lic.LicenseID, force) {
		return RefreshSkipped
	}
	markRefreshChecked(lic.LicenseID)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	remote, err := fetchLatestArtifact(ctx, refreshServerURL(configPaths), lic.LicenseID)
	if err != nil {
		log.Debug("license", "auto-refresh check failed - keeping on-disk license", "error", err.Error())
		return RefreshFailed
	}
	if remote.Revoked {
		_ = MarkRevoked(lic.LicenseID, true)
		log.Error("license", "the server reports this license has been revoked - supporter features are now disabled. contact nfrastack for renewal.",
			"license_id", lic.LicenseID)
		return RefreshRevoked
	}
	if remote.Artifact == "" {
		return RefreshUnchanged
	 }
	return installVerifiedArtifact(lic, remote.Artifact)
}

func ApplyRefreshedArtifact(artifact string) {
	lic, err := license.Installed()
	if err != nil || lic == nil || lic.LicenseID == "" {
		return
	}
	if lic.LicenseClass == "trial" {
		return
	}
	installVerifiedArtifact(lic, artifact)
}

func installVerifiedArtifact(lic *license.License, artifact string) RefreshOutcome {
	newLic, err := license.Parse(artifact)
	if err != nil {
		log.Debug("license", "renewed artifact failed verification - keeping on-disk license", "error", err.Error())
		return RefreshFailed
	}
	if newLic.LicenseID != lic.LicenseID {
		log.Debug("license", "renewed artifact is for a different license - keeping on-disk license")
		return RefreshFailed
	}
	curExp, curOK := lic.ExpiryTime()
	newExp, newOK := newLic.ExpiryTime()
	if !newOK || (curOK && !newExp.After(curExp)) {
		return RefreshUnchanged
	}
	cachePath := license.RefreshCachePath()
	if cachePath != "" {
		if err := swapLicenseFile(cachePath, artifact); err != nil {
			log.Debug("license", "could not write refresh cache", "error", err.Error())
		}
	}
	target := license.LoadedFrom()
	if target == "" || target == cachePath {
		if cachePath == "" {
			log.Warn("license", "a renewed license is ready but there is no state dir to persist it and the install source is not a file - update DBBACKUP_LICENSE (or license.file) with the emailed artifact",
				"license_id", lic.LicenseID, "expires_at", newLic.ExpiresAt)
			return RefreshManual
		}
		license.Reload()
		log.Warn("license", "license auto-renewed - new expiry applied, no action needed",
			"license_id", lic.LicenseID, "expires_at", newLic.ExpiresAt)
		return RefreshRefreshed
	}
	if err := swapLicenseFile(target, artifact); err != nil {
		log.Warn("license", "a renewed license is ready but the file could not be updated - install the emailed artifact by hand",
			"path", target, "error", err.Error(), "expires_at", newLic.ExpiresAt)
		return RefreshManual
	}
	license.Reload()
	log.Warn("license", "license auto-renewed - new expiry applied, no action needed",
		"license_id", lic.LicenseID, "expires_at", newLic.ExpiresAt)
	return RefreshRefreshed
}

func swapLicenseFile(path, artifact string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".db-backup.lic.*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.WriteString(artifact + "\n"); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}
