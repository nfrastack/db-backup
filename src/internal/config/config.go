// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/database/objects"
	"github.com/nfrastack/db-backup/internal/license"
	"gopkg.in/yaml.v3"
)

type Config struct {
	Concurrency     int                    `yaml:"concurrency,omitempty"`
	Defaults        *DefaultsConfig        `yaml:"defaults"`
	Log             *LogConfig             `yaml:"log,omitempty"`
	Jobs            []JobConfig            `yaml:"jobs"`
	Restore         *RestoreConfig         `yaml:"restore,omitempty"`
	License         *LicenseConfig         `yaml:"license,omitempty"`
	Profiles        *ProfilesConfig        `yaml:"profiles,omitempty"`
	State           *StateConfig           `yaml:"state,omitempty"`
	Journal         *JournalConfig         `yaml:"journal,omitempty"`
	Stats           *StatsConfig           `yaml:"stats,omitempty"`
	CheckNewVersion *CheckNewVersionConfig `yaml:"check_new_version,omitempty"`
	TempDir         string                 `yaml:"temp_dir,omitempty"`

	Connections          map[string]ConnConfig         `yaml:"-"`
	Databases            map[string]DbProfile          `yaml:"-"`
	StorageProfiles      map[string]StorageConfig      `yaml:"-"`
	BackupProfiles       map[string]BackupProfile      `yaml:"-"`
	MaintenanceProfiles  map[string]MaintenanceConfig  `yaml:"-"`
	EncryptionProfiles   map[string]EncryptionConfig   `yaml:"-"`
	ArchiveProfiles      map[string]ArchiveConfig      `yaml:"-"`
	NotificationProfiles map[string]NotificationConfig `yaml:"-"`
	RestoreProfiles      map[string]RestoreConfig      `yaml:"-"`
}

var SupporterResolveRestore = func(c *Config, r *RestoreConfig) error { return nil }

var SupporterValidateNotifications = func(c *NotificationConfig) error {
	if c != nil {
		for name, cfg := range c.Destinations {
			if strings.TrimSpace(name) == "" {
				return fmt.Errorf("notification destination name is required")
			}
			if cfg == nil {
				return fmt.Errorf("notification destination %q is not configured", name)
			}
			providerType, _ := cfg["type"].(string)
			if strings.TrimSpace(providerType) == "" {
				return fmt.Errorf("notification destination %q requires a type", name)
			}
		}
		for _, eventType := range c.Events {
			if strings.HasPrefix(eventType, "artifact.") {
				return fmt.Errorf("artifact notification events require Supporter")
			}
		}
	}
	return nil
}

type ProfilesConfig struct {
	Connections   map[string]ConnConfig         `yaml:"connections,omitempty"`
	Databases     map[string]DbProfile          `yaml:"databases,omitempty"`
	Backup        map[string]BackupProfile      `yaml:"backup,omitempty"`
	Storage       map[string]StorageConfig      `yaml:"storage,omitempty"`
	Encryption    map[string]EncryptionConfig   `yaml:"encryption,omitempty"`
	Maintenance   map[string]MaintenanceConfig  `yaml:"maintenance,omitempty"`
	Archive       map[string]ArchiveConfig      `yaml:"archive,omitempty"`
	Notifications map[string]NotificationConfig `yaml:"notifications,omitempty"`
	Restore       map[string]RestoreConfig      `yaml:"restore,omitempty"`
}

type LogConfig struct {
	Level        string `yaml:"level,omitempty"`
	Format       string `yaml:"format,omitempty"`
	Type         string `yaml:"type,omitempty"`
	Path         string `yaml:"path,omitempty"`
	User         string `yaml:"user,omitempty"`
	Group        string `yaml:"group,omitempty"`
	FileMode     string `yaml:"file_mode,omitempty"`
	DirMode      string `yaml:"dir_mode,omitempty"`
	Colour       *bool  `yaml:"colour,omitempty"`
	Prefix       *bool  `yaml:"prefix,omitempty"`
	PrefixFormat string `yaml:"prefix_format,omitempty"`
	SessionID    *bool  `yaml:"session_id,omitempty"`
	RunID        *bool  `yaml:"run_id,omitempty"`
	Timings      *bool  `yaml:"timings,omitempty"`
	SizeFormat   string `yaml:"size_format,omitempty"`
	Timezone     string `yaml:"timezone,omitempty"`
	UTC          *bool  `yaml:"utc,omitempty"`
	LevelStyle   string `yaml:"level_style,omitempty"`
	TimeQuoted   *bool  `yaml:"time_quoted,omitempty"`
	Events       *bool  `yaml:"events,omitempty"`
	Progress     *bool  `yaml:"progress,omitempty"`
	TaskEvents   *bool  `yaml:"task_events,omitempty"`
	TaskProgress *bool  `yaml:"task_progress,omitempty"`
}

type ConnConfig struct {
	Type         string              `yaml:"type"`
	Host         string              `yaml:"host"`
	Port         int                 `yaml:"port"`
	User         string              `yaml:"user"`
	Pass         string              `yaml:"pass"`
	Version      int                 `yaml:"version,omitempty"`
	InfluxMode   string              `yaml:"influx_mode,omitempty"`
	Connectivity *ConnectivityConfig `yaml:"connectivity,omitempty"`
	TLS          *TLSConfig          `yaml:"tls,omitempty"`
	AuthSource   string              `yaml:"auth_source,omitempty"`
}

type RestoreConfig struct {
	File            string                 `yaml:"file"`
	Base            string                 `yaml:"base,omitempty"`
	Connection      string                 `yaml:"connection"`
	StorageRef      string                 `yaml:"storage"`
	ProfileRef      string                 `yaml:"profile,omitempty"`
	Identity        string                 `yaml:"identity,omitempty"`
	Passphrase      string                 `yaml:"passphrase,omitempty"`
	CreateDB        *bool                  `yaml:"create_db,omitempty"`
	Verify          *bool                  `yaml:"verify,omitempty"`
	PhysicalRestore *PhysicalRestoreLimits `yaml:"physical_restore,omitempty"`
	Staging         *RestoreStagingLimits  `yaml:"staging,omitempty"`
	Type            string                 `yaml:"-"`
	Host            string                 `yaml:"-"`
	Port            int                    `yaml:"-"`
	User            string                 `yaml:"-"`
	Pass            string                 `yaml:"-"`
	AuthSource      string                 `yaml:"-"`
	TLS             *TLSConfig             `yaml:"-"`
	Storage         *StorageConfig         `yaml:"-"`
}

type LicenseConfig struct {
	File        string `yaml:"file,omitempty"`
	InstallDir  string `yaml:"install_dir,omitempty"`
	WarnDays    int    `yaml:"warn_days,omitempty"`
	AutoRefresh *bool  `yaml:"auto_refresh,omitempty"`
}

type StateConfig struct {
	Dir string `yaml:"dir,omitempty"`
}

// usage statistics
const DefaultStatsFrequency = "daily"

type StatsConfig struct {
	Enabled       bool   `yaml:"enabled"`
	ServerURL     string `yaml:"server_url,omitempty"`
	DumpPath      string `yaml:"dump_path,omitempty"`
	DumpRetention string `yaml:"dump_retention,omitempty"`
}

// state directory
// linux /var/lib/dbb
// freebsd /var/lib/dbb
// macos ~/Library/Application Support/dbb
// windows %APPDATA%\dbb
var stateDirHome = os.UserHomeDir
var stateDirProbe = dirWritable

// check for new version
// hardcoded default interval - needs to be enabled to be effective
const DefaultCheckNewVersionFrequency = "daily"

// whether version checking should run. unset defaults to true
type CheckNewVersionConfig struct {
	Enabled   *bool  `yaml:"enabled,omitempty"`
	Frequency string `yaml:"frequency,omitempty"`
}

// runtime identity for usage stats written to <state.dir>/stats.json
type StatsState struct {
	InstanceID   string `json:"instance_id"`
	LastReportAt string `json:"last_report_at,omitempty"`
}

// version check state <state.dir>/version.json
type VersionState struct {
	Checks          int                   `json:"c,omitempty"`
	EventAckAt      string                `json:"ack,omitempty"`
	LastCheckAt     string                `json:"at,omitempty"`
	Notices         map[string]NoticeShow `json:"n,omitempty"`
	PreviousVersion string                `json:"prev,omitempty"`
}

type NoticeShow struct {
	Count     int    `json:"c"`
	LastShown string `json:"t,omitempty"`
	LastCheck int    `json:"k,omitempty"`
}

type JobLogConfig struct {
	Events   *bool `yaml:"events,omitempty"`
	Progress *bool `yaml:"progress,omitempty"`
}

type DefaultsConfig struct {
	Backup        *BackupConfig       `yaml:"backup"`
	Compression   *CompressionConfig  `yaml:"compression"`
	Checksum      string              `yaml:"checksum"`
	Storage       *StorageConfig      `yaml:"storage"`
	TLS           *TLSConfig          `yaml:"tls"`
	Retention     *RetentionConfig    `yaml:"retention"`
	Archive       *ArchiveConfig      `yaml:"archive"`
	Notifications string              `yaml:"notifications,omitempty"`
	Hooks         *HooksConfig        `yaml:"hooks"`
	Connectivity  *ConnectivityConfig `yaml:"connectivity,omitempty"`
	Progress      *bool               `yaml:"progress,omitempty"`
	Log           *JobLogConfig       `yaml:"log,omitempty"`
	LogEvents     *bool               `yaml:"log_events,omitempty"`
	LogProgress   *bool               `yaml:"log_progress,omitempty"`
}

type HooksConfig struct {
	Pre  []string `yaml:"pre"`
	Post []string `yaml:"post"`
}

type ConnectivityConfig struct {
	Enabled       *bool  `yaml:"enabled"`
	Method        string `yaml:"method"`
	RetryInterval int    `yaml:"retry_interval"`
	Timeout       int    `yaml:"timeout"`
}

func (c *ConnectivityConfig) IsEnabled() bool {
	return c != nil && (c.Enabled == nil || *c.Enabled)
}

func (c *ConnectivityConfig) UnmarshalYAML(value *yaml.Node) error {
	type plain ConnectivityConfig
	var p plain
	if err := value.Decode(&p); err != nil {
		return err
	}
	var fields map[string]any
	if err := value.Decode(&fields); err != nil {
		return err
	}
	for k := range fields {
		switch k {
		case "enabled", "method", "retry_interval", "timeout":
		default:
			return fmt.Errorf("connectivity: unknown field %q (want enabled|method|retry_interval|timeout)", k)
		}
	}
	*c = ConnectivityConfig(p)
	return nil
}

//go:fix inline
func BoolPtr(b bool) *bool {
	return new(b)
}

const (
	MethodNone   = "none"
	MethodSimple = "simple"
	MethodFull   = "full"
)

type JournalConfig struct {
	Type             string  `yaml:"type"`
	DSN              string  `yaml:"dsn,omitempty"`
	Enabled          *bool   `yaml:"enabled,omitempty"`
	Capture          *string `yaml:"capture,omitempty"`
	Retention        *string `yaml:"retention,omitempty"`
	HistoryRetention *string `yaml:"history_retention,omitempty"`
}

type JobJournalConfig struct {
	Capture *string `yaml:"capture,omitempty"`
}

func MaxJobWithin(jobs []JobConfig) time.Duration {
	var best time.Duration
	for i := range jobs {
		r := jobs[i].Retention
		if r == nil || r.Within == "" {
			continue
		}
		if d, err := ParseRetention(r.Within); err == nil && d > best {
			best = d
		}
	}
	return best
}

func (c *Config) JournalTraceRetention(fallback time.Duration) time.Duration {
	if c != nil && c.Journal != nil && c.Journal.Retention != nil && *c.Journal.Retention != "" {
		if d, err := ParseRetention(*c.Journal.Retention); err == nil {
			return d
		}
	}
	best := fallback
	if c != nil {
		if derived := MaxJobWithin(c.Jobs); derived > 0 {
			best = derived
		}
	}
	return best
}

func (c *Config) JournalHistoryRetention() (time.Duration, bool) {
	if c == nil || c.Journal == nil || c.Journal.HistoryRetention == nil || *c.Journal.HistoryRetention == "" {
		return 0, false
	}
	d, err := ParseRetention(*c.Journal.HistoryRetention)
	if err != nil || d <= 0 {
		return 0, false
	}
	return d, true
}

type StartupConfig struct {
	State           *StateConfig           `yaml:"state,omitempty"`
	Journal         *JournalConfig         `yaml:"journal,omitempty"`
	Stats           *StatsConfig           `yaml:"stats,omitempty"`
	CheckNewVersion *CheckNewVersionConfig `yaml:"check_new_version,omitempty"`
	TempDir         string                 `yaml:"temp_dir,omitempty"`
}

func (c *Config) EffectiveRestore(profileName string) (*RestoreConfig, error) {
	if c == nil {
		return nil, nil
	}
	if profileName != "" {
		prof, ok := c.RestoreProfiles[profileName]
		if !ok {
			return nil, nil
		}
		r := prof
		if err := c.ResolveRestore(&r); err != nil {
			return nil, err
		}
		return &r, nil
	}
	return c.Restore, nil
}

func (v *CheckNewVersionConfig) IsEnabled() bool {
	if v == nil || v.Enabled == nil {
		return true
	}
	return *v.Enabled
}

func LoadConfig(paths ...string) (*Config, error) {
	var cfg Config

	b, err := loadMerged(paths)
	if err != nil {
		return nil, err
	}
	if b != nil {
		if err := yaml.Unmarshal(b, &cfg); err != nil {
			return nil, fmt.Errorf("parsing config: %w", err)
		}
	}

	cfg.mergeProfiles()

	for name, profile := range cfg.NotificationProfiles {
		if err := profile.Validate(); err != nil {
			return nil, fmt.Errorf("notification profile %q: %w", name, err)
		}
	}

	if cfg.Stats != nil && cfg.Stats.DumpRetention != "" {
		if _, err := ParseRetention(cfg.Stats.DumpRetention); err != nil {
			return nil, fmt.Errorf("stats.dump_retention: %w", err)
		}
	}
	if err := cfg.CheckNewVersion.Validate(); err != nil {
		return nil, err
	}

	for i := range cfg.Jobs {
		cfg.resolveJob(&cfg.Jobs[i])
		if err := cfg.Jobs[i].ValidateWithEncryptionProfiles(cfg.EncryptionProfiles); err != nil {
			return nil, err
		}
		if len(cfg.Jobs[i].StorageProfiles) == 0 {
			if cfg.Jobs[i].UploadMode != "" {
				fmt.Fprintf(os.Stderr, "WARN: job %q upload_mode is set without a storage profiles list - ignored\n", cfg.Jobs[i].Name)
			}
			if cfg.Jobs[i].OnStorageFailure != "" {
				fmt.Fprintf(os.Stderr, "WARN: job %q on_storage_failure is set without a storage profiles list - ignored\n", cfg.Jobs[i].Name)
			}
		} else {
			if err := ValidateStorageProfiles(&cfg.Jobs[i], cfg.StorageProfiles); err != nil {
				return nil, err
			}
		}
	}

	for i := range cfg.Jobs {
		if err := resolveSecrets(&cfg.Jobs[i]); err != nil {
			return nil, err
		}
	}

	for _, job := range cfg.Jobs {
		if job.Backup != nil && (job.Backup.FullEvery > 0 || job.Backup.FullAfter != "") {
			if err := license.AllowIncremental(); err != nil {
				if job.Backup.FullEvery > 0 {
					fmt.Fprintf(os.Stderr, "WARN: job %q backup.full_every=%d requires Supporter license (incremental) - ignored\n", job.Name, job.Backup.FullEvery)
					job.Backup.FullEvery = 0
				}
				if job.Backup.FullAfter != "" {
					fmt.Fprintf(os.Stderr, "WARN: job %q backup.full_after=%q requires Supporter license (incremental) - ignored\n", job.Name, job.Backup.FullAfter)
					job.Backup.FullAfter = ""
				}
			}
		}
	}

	if len(cfg.Jobs) == 0 && cfg.Restore == nil && len(cfg.RestoreProfiles) == 0 {
		return nil, fmt.Errorf("no backup jobs or restore target configured")
	}

	if err := cfg.ResolveRestore(cfg.Restore); err != nil {
		return nil, fmt.Errorf("restore: %w", err)
	}

	return &cfg, nil
}

func LoadLicenseConfig(paths ...string) (*LicenseConfig, error) {
	var cfg Config
	b, err := loadMerged(paths)
	if err != nil {
		return nil, err
	}
	if b == nil {
		return nil, nil
	}
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}
	return cfg.License, nil
}
func LoadLogConfig(paths ...string) (*LogConfig, error) {
	var cfg Config
	b, err := loadMerged(paths)
	if err != nil {
		return nil, err
	}
	if b == nil {
		return nil, nil
	}
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}
	return cfg.Log, nil
}

// reads just the state, stats and check_new_version sections of the config file without validating jobs or performing env/file secret resolution
func LoadStartupConfig(paths ...string) (*StartupConfig, error) {
	var cfg Config
	b, err := loadMerged(paths)
	if err != nil {
		return nil, err
	}
	if b == nil {
		return nil, nil
	}
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}
	if cfg.Stats != nil && cfg.Stats.DumpRetention != "" {
		if _, err := ParseRetention(cfg.Stats.DumpRetention); err != nil {
			return nil, fmt.Errorf("stats.dump_retention: %w", err)
		}
	}
	if err := cfg.CheckNewVersion.Validate(); err != nil {
		return nil, err
	}
	return &StartupConfig{State: cfg.State, Journal: cfg.Journal, Stats: cfg.Stats, CheckNewVersion: cfg.CheckNewVersion, TempDir: cfg.TempDir}, nil
}

func LoadStorageProfile(paths []string, name string) (*StorageConfig, error) {
	var cfg Config
	b, err := loadMerged(paths)
	if err != nil {
		return nil, err
	}
	if b != nil {
		if err := yaml.Unmarshal(b, &cfg); err != nil {
			return nil, fmt.Errorf("parsing config: %w", err)
		}
	}
	cfg.mergeProfiles()
	prof, ok := cfg.StorageProfiles[name]
	if !ok {
		return nil, fmt.Errorf("storage profile %q not found in %s", name, strings.Join(paths, ", "))
	}
	if err := prof.resolveSecrets(); err != nil {
		return nil, fmt.Errorf("storage profile %q: %w", name, err)
	}
	return &prof, nil
}
func ParseRetention(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	switch s {
	case "0":
		return 0, nil
	case "-1":
		return -1, nil
	}

	num := s
	mult := time.Second
	switch {
	case strings.HasSuffix(s, "s"):
		num = strings.TrimSuffix(s, "s")
		mult = time.Second
	case strings.HasSuffix(s, "m"):
		num = strings.TrimSuffix(s, "m")
		mult = time.Minute
	case strings.HasSuffix(s, "h"):
		num = strings.TrimSuffix(s, "h")
		mult = time.Hour
	case strings.HasSuffix(s, "d"):
		num = strings.TrimSuffix(s, "d")
		mult = 24 * time.Hour
	default:
		return 0, fmt.Errorf("invalid %q: expected 0, -1, or a duration like 30d, 24h, 30m, 90s", s)
	}
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid %q: expected 0, -1, or a duration like 30d, 24h, 30m, 90s", s)
	}
	return time.Duration(n) * mult, nil
}

func ReadStatsState(stateDir string) (*StatsState, error) {
	p := StatsStatePath(stateDir)
	if p == "" {
		return &StatsState{}, nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return &StatsState{}, nil
		}
		return nil, fmt.Errorf("reading stats state: %w", err)
	}
	var st StatsState
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("parsing stats state: %w", err)
	}
	return &st, nil
}
func (c *Config) ResolveRestore(r *RestoreConfig) error {
	if r == nil {
		return nil
	}
	return SupporterResolveRestore(c, r)
}

func (c *Config) ResolveRestoreProfile(name string) (*RestoreConfig, error) {
	if c == nil || c.RestoreProfiles == nil {
		return nil, nil
	}
	prof, ok := c.RestoreProfiles[name]
	if !ok {
		return nil, nil
	}
	r := prof
	if err := c.ResolveRestore(&r); err != nil {
		return nil, err
	}
	return &r, nil
}

func ResolveStateDir(configured string) string {
	if configured != "" {
		return configured
	}
	if d := os.Getenv("DBBACKUP_HOME"); d != "" {
		return d
	}
	dir := DefaultStateDir()
	if stateDirProbe(dir) {
		return dir
	}
	if home, err := stateDirHome(); err == nil && home != "" {
		return filepath.Join(home, ".local", "state", "dbb")
	}
	return dir
}

func ResolveStorageArg(configPaths []string, profile, path string) (*StorageConfig, error) {
	if profile != "" {
		if len(configPaths) == 0 {
			return nil, fmt.Errorf("--storage-profile requires -c <config>")
		}
		return LoadStorageProfile(configPaths, profile)
	}
	return &StorageConfig{Backend: "filesystem", Path: path}, nil
}

func ResolveTempDir(configured string) string {
	if configured != "" {
		return configured
	}
	if d := os.Getenv("TMPDIR"); d != "" {
		return d
	}
	return os.TempDir()
}

func StatsStatePath(stateDir string) string {
	if stateDir == "" {
		return ""
	}
	return filepath.Join(stateDir, "stats.json")
}

func (v *CheckNewVersionConfig) Validate() error {
	if v == nil {
		return nil
	}
	switch v.Frequency {
	case "", "hourly", "daily", "weekly", "monthly":
		return nil
	}
	return fmt.Errorf("check_new_version.frequency must be hourly, daily, weekly or monthly (got %q)", v.Frequency)
}

func (c *ConnectivityConfig) Validate() error {
	if c == nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(c.Method)) {
	case "", MethodFull:
		c.Method = MethodFull
	case MethodNone, MethodSimple:

	default:
		return fmt.Errorf("connectivity.method: invalid value %q (want none|simple|full)", c.Method)
	}
	return nil
}

func WriteStatsState(stateDir string, st *StatsState) error {
	p := StatsStatePath(stateDir)
	if p == "" {
		return nil
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return fmt.Errorf("creating state dir: %w", err)
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("serializing usage stats state: %w", err)
	}
	b = append(b, '\n')
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("writing usage stats state: %w", err)
	}
	return os.Rename(tmp, p)
}

func ReadInstanceID(stateDir string) string {
	st, err := ReadStatsState(stateDir)
	if err != nil || st == nil {
		return ""
	}
	return st.InstanceID
}

func EnsureInstanceID(stateDir string) (string, error) {
	if stateDir == "" {
		return "", errors.New("no state.dir configured - state is ephemeral")
	}
	st, err := ReadStatsState(stateDir)
	if err != nil {
		return "", err
	}
	if st.InstanceID != "" {
		return st.InstanceID, nil
	}
	st.InstanceID = newInstanceID()
	if err := WriteStatsState(stateDir, st); err != nil {
		return "", err
	}
	return st.InstanceID, nil
}

func newInstanceID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return fmt.Sprintf("%x", b[:])
}

func ReadVersionState(stateDir string) (*VersionState, error) {
	p := VersionStatePath(stateDir)
	if p == "" {
		return &VersionState{}, nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return &VersionState{}, nil
		}
		return nil, fmt.Errorf("reading version state: %w", err)
	}
	var st VersionState
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("parsing version state: %w", err)
	}
	return &st, nil
}

func VersionStatePath(stateDir string) string {
	if stateDir == "" {
		return ""
	}
	return filepath.Join(stateDir, "version.json")
}

func WriteVersionState(stateDir string, st *VersionState) error {
	p := VersionStatePath(stateDir)
	if p == "" {
		return nil
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return fmt.Errorf("creating state dir: %w", err)
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("serializing version state: %w", err)
	}
	b = append(b, '\n')
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("writing version state: %w", err)
	}
	return os.Rename(tmp, p)
}

func dirWritable(dir string) bool {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false
	}
	probe := filepath.Join(dir, ".write-test")
	f, err := os.OpenFile(probe, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return false
	}
	if err := f.Close(); err != nil {
		return false
	}
	return os.Remove(probe) == nil
}

func globMatchAny(patterns []string, s string) bool {
	for _, p := range patterns {
		if p == s || p == "*" {
			return true
		}
		if ok, _ := path.Match(p, s); ok {
			return true
		}
	}
	return false
}

func mergeProfileMaps[V any](flat, nested map[string]V) map[string]V {
	if len(nested) == 0 {
		return flat
	}
	if flat == nil {
		flat = make(map[string]V, len(nested))
	}
	for k, v := range nested {
		if _, exists := flat[k]; !exists {
			flat[k] = v
		}
	}
	return flat
}
func (c *Config) mergeProfiles() {
	if c.Profiles == nil {
		return
	}
	p := c.Profiles
	c.Connections = mergeProfileMaps(c.Connections, p.Connections)
	c.Databases = mergeProfileMaps(c.Databases, p.Databases)
	c.BackupProfiles = mergeProfileMaps(c.BackupProfiles, p.Backup)
	c.StorageProfiles = mergeProfileMaps(c.StorageProfiles, p.Storage)
	c.EncryptionProfiles = mergeProfileMaps(c.EncryptionProfiles, p.Encryption)
	c.MaintenanceProfiles = mergeProfileMaps(c.MaintenanceProfiles, p.Maintenance)
	c.ArchiveProfiles = mergeProfileMaps(c.ArchiveProfiles, p.Archive)
	c.NotificationProfiles = mergeProfileMaps(c.NotificationProfiles, p.Notifications)
	c.RestoreProfiles = mergeProfileMaps(c.RestoreProfiles, p.Restore)
}

func (c *Config) resolveJob(job *JobConfig) {

	var connConnectivity *ConnectivityConfig

	if job.DatabaseRef != "" {
		if c != nil && c.Databases != nil {
			if prof, ok := c.Databases[job.DatabaseRef]; ok {
				if job.Databases == nil {
					job.Databases = &DatabaseList{}
				}
				if len(job.Databases.Include) == 0 && len(prof.Include) > 0 && !job.unsetKey("databases") {
					job.Databases.Include = prof.Include
				}
				if len(job.Databases.Include) == 0 && prof.Name != "" && !job.unsetKey("databases") {
					job.Databases.Include = []string{prof.Name}
				}
				if len(job.Databases.Exclude) == 0 && len(prof.Exclude) > 0 && !job.unsetKey("databases") {
					job.Databases.Exclude = prof.Exclude
				}
				if !job.unsetKey("databases") {
					job.Databases.Objects = objects.MergeObjects(prof.Objects, job.Databases.Objects)
					job.Databases.Options = objects.MergeOptions(prof.Options, job.Databases.Options)
				}
				if job.Databases.Tables == nil && prof.Tables != nil && !job.unsetKey("tables") {
					t := *prof.Tables
					job.Databases.Tables = &t
				}

				if prof.Connection != "" && c.Connections != nil {
					if conn, ok := c.Connections[prof.Connection]; ok {
						if job.Type == "" && !job.unsetKey("type") {
							job.Type = conn.Type
						}
						if job.Host == "" && !job.unsetKey("host") {
							job.Host = conn.Host
						}
						if job.Port == 0 && !job.unsetKey("port") {
							job.Port = conn.Port
						}
						if job.User == "" && !job.unsetKey("user") {
							job.User = conn.User
						}
						if job.Pass == "" && !job.unsetKey("pass") {
							job.Pass = conn.Pass
						}
						if job.Version == 0 && !job.unsetKey("version") {
							job.Version = conn.Version
						}
						if job.InfluxMode == "" && !job.unsetKey("influx_mode") {
							job.InfluxMode = conn.InfluxMode
						}
						if job.AuthSource == "" && !job.unsetKey("auth_source") {
							job.AuthSource = conn.AuthSource
						}
						if job.TLS == nil && conn.TLS != nil && !job.unsetKey("tls") {
							cp := *conn.TLS
							job.TLS = &cp
						}
						if conn.Connectivity != nil && !job.unsetKey("connectivity") {
							cp := *conn.Connectivity
							connConnectivity = &cp
						}
					} else {
						fmt.Fprintf(os.Stderr, "WARN: connection %q for database profile %q not found\n", prof.Connection, job.DatabaseRef)
					}
				}
			} else {
				if job.Databases == nil {
					job.Databases = &DatabaseList{}
				}
				if len(job.Databases.Include) == 0 {
					job.Databases.Include = []string{job.DatabaseRef}
				}
			}
		} else if job.Databases == nil {
			job.Databases = &DatabaseList{Include: []string{job.DatabaseRef}}
		}
	}

	if job.Databases != nil && !job.unsetKey("databases") {
		job.Databases.Objects = objects.MergeObjects(nil, job.Databases.Objects)
		job.Databases.Options = objects.MergeOptions(nil, job.Databases.Options)
	}

	if !job.splitDBSet {
		job.SplitDB = true
	}

	if job.Blackout != nil && len(*job.Blackout) > 0 {
		if job.Schedule == nil {
			job.Schedule = &Schedule{}
		}
		if job.Schedule.Blackout == nil || len(*job.Schedule.Blackout) == 0 {
			job.Schedule.Blackout = job.Blackout
		}
	}

	if job.Encryption != "" && c != nil && c.EncryptionProfiles != nil {
		if prof, ok := c.EncryptionProfiles[job.Encryption]; ok {
			job.EncryptionType = prof.Type
			if prof.Passphrase != "" {
				job.EncryptionIdentity = prof.Passphrase
				job.EncryptionIdentities = []string{prof.Passphrase}
			} else {
				job.EncryptionIdentities = prof.Recipients
			}
		} else {
			fmt.Fprintf(os.Stderr, "WARN: encryption profile %q not found\n", job.Encryption)
		}
	}

	if job.BackupRef != "" && c != nil && c.BackupProfiles != nil {
		if prof, ok := c.BackupProfiles[job.BackupRef]; ok {
			if job.Backup == nil {
				job.Backup = &BackupConfig{}
			}
			if !job.Backup.unsetKey("strategy") && job.Backup.Strategy == "" && prof.Strategy != "" {
				job.Backup.Strategy = prof.Strategy
			}
			if !job.Backup.unsetKey("filename") && job.Backup.Filename == "" {
				job.Backup.Filename = prof.Filename
			}
			if job.Compression == nil && prof.Compression != nil && !job.unsetKey("compression") {
				cp := *prof.Compression
				job.Compression = &cp
			}
			if job.Checksum == "" && prof.Checksum != "" && !job.unsetKey("checksum") {
				job.Checksum = prof.Checksum
			}
			if job.Retention == nil && prof.Retention != nil && !job.unsetKey("retention") {
				r := *prof.Retention
				job.Retention = &r
			}
		} else {
			fmt.Fprintf(os.Stderr, "WARN: backup profile %q not found\n", job.BackupRef)
		}
	}

	if job.StorageRef != "" && c != nil && c.StorageProfiles != nil {
		if prof, ok := c.StorageProfiles[job.StorageRef]; ok {
			if job.Storage == nil {
				sp := prof
				job.Storage = &sp
			} else {
				mergeStorage(job.Storage, &prof)
			}
		} else {
			fmt.Fprintf(os.Stderr, "WARN: storage profile %q not found\n", job.StorageRef)
		}
	}

	if len(job.StorageProfiles) > 0 && c != nil && c.StorageProfiles != nil {
		for i := range job.StorageProfiles {
			if prof, ok := c.StorageProfiles[job.StorageProfiles[i].StorageProfile]; ok {
				sp := prof
				job.StorageProfiles[i].Storage = &sp
			}
		}
		if job.Storage == nil {
			if job.StorageProfiles[0].Storage != nil {
				primary := *job.StorageProfiles[0].Storage
				job.Storage = &primary
			}
		} else if job.StorageProfiles[0].Storage != nil {
			mergeStorage(job.Storage, job.StorageProfiles[0].Storage)
		}
	}

	if job.Compression == nil {
		if c != nil && c.Defaults != nil && c.Defaults.Compression != nil {
			cp := *c.Defaults.Compression
			job.Compression = &cp
		} else {
			job.Compression = &CompressionConfig{Type: "zstd", Level: 3, Threads: 1}
		}
	}

	if !job.unsetKey("compression") {
		if job.Compression.Type == "" {
			job.Compression.Type = "zstd"
		}
		if job.Compression.Level == 0 {
			job.Compression.Level = 3
		}
	}
	if job.unsetKey("compression") {
		job.Compression = &CompressionConfig{}
	}

	if job.Checksum == "" {
		if !job.unsetKey("checksum") && c != nil && c.Defaults != nil && c.Defaults.Checksum != "" {
			job.Checksum = c.Defaults.Checksum
		} else {
			job.Checksum = "md5"
		}
	}

	if job.Storage == nil {
		if c != nil && c.Defaults != nil && c.Defaults.Storage != nil && !job.unsetKey("storage") {
			cp := *c.Defaults.Storage
			job.Storage = &cp
		} else {
			job.Storage = &StorageConfig{Backend: "filesystem"}
		}
	}

	if job.Storage.Backend == "" && job.Storage.unsetKey("backend") {
		job.Storage.Backend = "filesystem"
	}
	if job.Storage.FileMode == "" {
		job.Storage.FileMode = "600"
	}
	if job.Storage.DirMode == "" {
		job.Storage.DirMode = "700"
	}

	if job.TLS == nil {
		if c != nil && c.Defaults != nil && c.Defaults.TLS != nil && !job.unsetKey("tls") {
			cp := *c.Defaults.TLS
			job.TLS = &cp
		} else {
			job.TLS = &TLSConfig{}
		}
	}

	if job.Backup == nil && c != nil && c.Defaults != nil && c.Defaults.Backup != nil && !job.unsetKey("backup") {
		cp := *c.Defaults.Backup
		job.Backup = &cp
	}
	if job.Backup == nil {
		job.Backup = &BackupConfig{}
	}

	if job.Connectivity == nil {
		switch {
		case !job.unsetKey("connectivity") && connConnectivity != nil:
			job.Connectivity = connConnectivity
		case !job.unsetKey("connectivity") && c != nil && c.Defaults != nil && c.Defaults.Connectivity != nil:
			cp := *c.Defaults.Connectivity
			job.Connectivity = &cp
		default:
			job.Connectivity = &ConnectivityConfig{
				Enabled:       new(true),
				Method:        MethodFull,
				RetryInterval: 5,
				Timeout:       30,
			}
		}
	}
	if err := job.Connectivity.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "WARN: job %q: %v\n", job.Name, err)
	}

	if job.Maintenance != "" && c != nil && c.MaintenanceProfiles != nil {
		if prof, ok := c.MaintenanceProfiles[job.Maintenance]; ok {
			mc := prof
			job.MaintenanceCfg = &mc
		} else {
			fmt.Fprintf(os.Stderr, "WARN: maintenance profile %q not found\n", job.Maintenance)
		}
	}

	notificationRef := job.Notifications
	if notificationRef == "" && c != nil && c.Defaults != nil {
		notificationRef = c.Defaults.Notifications
	}
	if notificationRef != "" && c != nil && c.NotificationProfiles != nil {
		if prof, ok := c.NotificationProfiles[notificationRef]; ok {
			nc := prof
			nc.ProfileName = notificationRef
			job.NotificationCfg = &nc
		} else {
			fmt.Fprintf(os.Stderr, "WARN: notification profile %q not found\n", notificationRef)
		}
	}

	if job.ArchiveRef != "" && c != nil && c.ArchiveProfiles != nil {
		if prof, ok := c.ArchiveProfiles[job.ArchiveRef]; ok {
			a := prof
			job.Archive = &a
		} else {
			fmt.Fprintf(os.Stderr, "WARN: archive profile %q not found\n", job.ArchiveRef)
		}
	}

	if job.Retention == nil && c != nil && c.Defaults != nil && c.Defaults.Retention != nil && !job.unsetKey("retention") {
		r := *c.Defaults.Retention
		job.Retention = &r
	}
	if job.Archive == nil && c != nil && c.Defaults != nil && c.Defaults.Archive != nil && !job.unsetKey("archive") {
		a := *c.Defaults.Archive
		job.Archive = &a
	}
	if job.Archive != nil {
		job.Archive.resolveStorage(c)
	}
	if job.Hooks == nil && c != nil && c.Defaults != nil && c.Defaults.Hooks != nil && !job.unsetKey("hooks") {
		h := *c.Defaults.Hooks
		job.Hooks = &h
	}
	if job.Progress == nil && c != nil && c.Defaults != nil && c.Defaults.Progress != nil && !job.unsetKey("progress") {
		p := *c.Defaults.Progress
		job.Progress = &p
	}
	if job.Log == nil {
		job.Log = &JobLogConfig{}
	}
	var defaultLog *JobLogConfig
	var defaultLogEvents, defaultLogProgress *bool
	if c != nil && c.Defaults != nil {
		defaultLog = c.Defaults.Log
		defaultLogEvents = c.Defaults.LogEvents
		defaultLogProgress = c.Defaults.LogProgress
	}
	if job.Log.Events == nil {
		switch {
		case job.LogEvents != nil:
			v := *job.LogEvents
			job.Log.Events = &v
			fmt.Fprintln(os.Stderr, "WARN: job log_events is deprecated; use log.events (removed in 5.4)")
		case defaultLog != nil && defaultLog.Events != nil:
			v := *defaultLog.Events
			job.Log.Events = &v
		case defaultLogEvents != nil:
			v := *defaultLogEvents
			job.Log.Events = &v
			fmt.Fprintln(os.Stderr, "WARN: defaults log_events is deprecated; use log.events (removed in 5.4)")
		}
	}
	if job.Log.Progress == nil {
		switch {
		case job.LogProgress != nil:
			v := *job.LogProgress
			job.Log.Progress = &v
			fmt.Fprintln(os.Stderr, "WARN: job log_progress is deprecated; use log.progress (removed in 5.4)")
		case defaultLog != nil && defaultLog.Progress != nil:
			v := *defaultLog.Progress
			job.Log.Progress = &v
		case defaultLogProgress != nil:
			v := *defaultLogProgress
			job.Log.Progress = &v
			fmt.Fprintln(os.Stderr, "WARN: defaults log_progress is deprecated; use log.progress (removed in 5.4)")
		}
	}
}

func validateRetentionWithin(s string) error {
	if err := license.AllowRetention(); err == nil {
		return nil
	}
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return nil
	}
	if before, ok := strings.CutSuffix(trimmed, "m"); ok {
		num := before
		if _, err := strconv.Atoi(strings.TrimSpace(num)); err != nil || strings.TrimSpace(num) == "" {
			return fmt.Errorf("invalid keep_within %q", s)
		}
		if n, _ := strconv.Atoi(strings.TrimSpace(num)); n <= 0 {
			return fmt.Errorf("invalid keep_within %q", s)
		}
		return nil
	}
	return fmt.Errorf("keep_within %q requires Supporter license (community supports minutes only, eg \"1440m\")", s)
}
