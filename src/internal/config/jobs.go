// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nfrastack/db-backup/internal/database/objects"
	"github.com/nfrastack/db-backup/internal/license"
	"gopkg.in/yaml.v3"
)

type ArchiveConfig struct {
	Last       int              `yaml:"last"`
	Within     string           `yaml:"within"`
	Path       string           `yaml:"path"`
	Retention  *RetentionConfig `yaml:"retention,omitempty"`
	Storage    *StorageConfig   `yaml:"storage"`
	StorageRef string           `yaml:"-"`
}

type BackupConfig struct {
	Strategy     string `yaml:"strategy"`
	Type         string `yaml:"type"`
	Filename     string `yaml:"filename"`
	CreateLatest *bool  `yaml:"create_latest,omitempty"`
	SchemaOnly   bool   `yaml:"schema_only"`
	FullEvery    int    `yaml:"full_every"`
	FullAfter    string `yaml:"full_after"`
	unsetKeys    map[string]bool
}

type BackupProfile struct {
	Strategy    string             `yaml:"strategy"`
	Filename    string             `yaml:"filename,omitempty"`
	Compression *CompressionConfig `yaml:"compression,omitempty"`
	Checksum    string             `yaml:"checksum,omitempty"`
	Retention   *RetentionConfig   `yaml:"retention,omitempty"`
}

type CompressionConfig struct {
	Type      string `yaml:"type"`
	Level     int    `yaml:"level"`
	Threads   int    `yaml:"threads,omitempty"`
	Rsyncable bool   `yaml:"rsyncable,omitempty"`
}

type DatabaseList struct {
	Include []string        `yaml:"include"`
	Exclude []string        `yaml:"exclude"`
	Tables  *TableFilter    `yaml:"tables,omitempty"`
	Objects objects.Objects `yaml:"objects,omitempty"`
	Options objects.Options `yaml:"options,omitempty"`
}

type DbProfile struct {
	Connection string          `yaml:"connection"`
	Name       string          `yaml:"name,omitempty"`
	Include    []string        `yaml:"include"`
	Exclude    []string        `yaml:"exclude"`
	Tables     *TableFilter    `yaml:"tables,omitempty"`
	Objects    objects.Objects `yaml:"objects,omitempty"`
	Options    objects.Options `yaml:"options,omitempty"`
}

type EncryptionConfig struct {
	Type       string   `yaml:"type"`
	Recipients []string `yaml:"recipients,omitempty"`
	Passphrase string   `yaml:"passphrase,omitempty"`
}

type JobConfig struct {
	Name                 string              `yaml:"name"`
	Type                 string              `yaml:"type"`
	Host                 string              `yaml:"host"`
	Port                 int                 `yaml:"port"`
	User                 string              `yaml:"user"`
	Pass                 string              `yaml:"pass"`
	Databases            *DatabaseList       `yaml:"databases"`
	Schedule             *Schedule           `yaml:"schedule"`
	Blackout             *Blackouts          `yaml:"blackout,omitempty"`
	Compression          *CompressionConfig  `yaml:"compression"`
	Checksum             string              `yaml:"checksum"`
	Storage              *StorageConfig      `yaml:"storage"`
	TLS                  *TLSConfig          `yaml:"tls"`
	Backup               *BackupConfig       `yaml:"backup"`
	Maintenance          string              `yaml:"maintenance"`
	Notifications        string              `yaml:"notifications,omitempty"`
	Encryption           string              `yaml:"encryption"`
	Version              int                 `yaml:"version,omitempty"`
	InfluxMode           string              `yaml:"influx_mode,omitempty"`
	Connectivity         *ConnectivityConfig `yaml:"connectivity"`
	AuthSource           string              `yaml:"-"`
	Retention            *RetentionConfig    `yaml:"retention"`
	Archive              *ArchiveConfig      `yaml:"archive"`
	Hooks                *HooksConfig        `yaml:"hooks"`
	LogLevel             string              `yaml:"log_level"`
	Log                  *JobLogConfig       `yaml:"log,omitempty"`
	Journal              *JobJournalConfig   `yaml:"journal,omitempty"`
	LogEvents            *bool               `yaml:"log_events,omitempty"`
	LogProgress          *bool               `yaml:"log_progress,omitempty"`
	LogPath              string              `yaml:"log_path,omitempty"`
	Timings              *bool               `yaml:"timings,omitempty"`
	Colour               *bool               `yaml:"colour,omitempty"`
	Progress             *bool               `yaml:"progress,omitempty"`
	SizeFormat           string              `yaml:"size_format,omitempty"`
	SplitDB              bool                `yaml:"split_db"`
	ConnectionRef        string              `yaml:"connection,omitempty"`
	DatabaseRef          string              `yaml:"database,omitempty"`
	StorageRef           string              `yaml:"storage_profile,omitempty"`
	BackupRef            string              `yaml:"backup_profile,omitempty"`
	StorageProfiles      []StorageEntry      `yaml:"-"`
	UploadMode           string              `yaml:"upload_mode,omitempty"`
	OnStorageFailure     string              `yaml:"on_storage_failure,omitempty"`
	ArchiveRef           string              `yaml:"-"`
	EncryptionType       string              `yaml:"-"`
	EncryptionIdentity   string              `yaml:"-"`
	EncryptionIdentities []string            `yaml:"-"`
	MaintenanceCfg       *MaintenanceConfig  `yaml:"-"`
	NotificationCfg      *NotificationConfig `yaml:"-"`
	RunID                string              `yaml:"-"`
	unsetKeys            map[string]bool
	splitDBSet           bool
}

type NotificationConfig struct {
	ProfileName  string                      `yaml:"-"`
	Enabled      *bool                       `yaml:"enabled,omitempty"`
	Events       []string                    `yaml:"events"`
	Webhook      *WebhookConfig              `yaml:"webhook,omitempty"`
	SMTP         *SMTPConfig                 `yaml:"smtp,omitempty"`
	Destinations map[string]map[string]any   `yaml:"destinations,omitempty"`
	Routing      map[string]any              `yaml:"routing,omitempty"`
	Delivery     *NotificationDeliveryConfig `yaml:"delivery,omitempty"`
	Digest       map[string]any              `yaml:"digest,omitempty"`
}

func (c *NotificationConfig) Validate() error {
	return SupporterValidateNotifications(c)
}

type NotificationDeliveryConfig struct {
	MaxAttempts int    `yaml:"max_attempts,omitempty"`
	StaleAfter  string `yaml:"stale_after,omitempty"`
}

type WebhookConfig struct {
	URL    string     `yaml:"url"`
	Secret string     `yaml:"secret,omitempty"`
	TLS    *TLSConfig `yaml:"tls,omitempty"`
}

type SMTPConfig struct {
	Host            string          `yaml:"host"`
	Port            int             `yaml:"port"`
	TLS             string          `yaml:"tls,omitempty"`
	TLSConfig       *TLSConfig      `yaml:"tls_config,omitempty"`
	Username        string          `yaml:"username,omitempty"`
	Password        string          `yaml:"password,omitempty"`
	From            string          `yaml:"from"`
	To              []string        `yaml:"to"`
	BCC             []string        `yaml:"bcc,omitempty"`
	HTML            bool            `yaml:"html,omitempty"`
	Format          string          `yaml:"format,omitempty"`
	Theme           string          `yaml:"theme,omitempty"`
	ThemeCSS        string          `yaml:"theme_css,omitempty"`
	DeliveryHeaders bool            `yaml:"delivery_headers,omitempty"`
	Footer          string          `yaml:"footer,omitempty"`
	Fields          map[string]bool `yaml:"fields,omitempty"`
}

type MaintenanceConfig struct {
	Schedule    string `yaml:"schedule"`
	Optimize    *bool  `yaml:"optimize,omitempty"`
	Vacuum      *bool  `yaml:"vacuum,omitempty"`
	Reindex     *bool  `yaml:"reindex,omitempty"`
	Analyze     *bool  `yaml:"analyze,omitempty"`
	CheckTables *bool  `yaml:"check_tables,omitempty"`
	Compact     *bool  `yaml:"compact,omitempty"`
	MemoryPurge *bool  `yaml:"memory_purge,omitempty"`
	// PostgreSQL PG19 maintenance (all optional, default off/zero = legacy behavior).
	VacuumSkipLocked       *bool    `yaml:"vacuum_skip_locked,omitempty"`
	VacuumTruncate         *bool    `yaml:"vacuum_truncate,omitempty"`
	VacuumParallel         *int     `yaml:"vacuum_parallel,omitempty"`
	VacuumBufferUsageLimit string   `yaml:"vacuum_buffer_usage_limit,omitempty"`
	VacuumCostDelayMs      *int     `yaml:"vacuum_cost_delay_ms,omitempty"`
	VacuumCostLimit        *int     `yaml:"vacuum_cost_limit,omitempty"`
	VacuumSchemas          []string `yaml:"vacuum_schemas,omitempty"`
	VacuumTables           []string `yaml:"vacuum_tables,omitempty"`
	VacuumExcludeTables    []string `yaml:"vacuum_exclude_tables,omitempty"`
	AnalyzeMode            string   `yaml:"analyze_mode,omitempty"`
	RepackTables           []string `yaml:"repack_tables,omitempty"`
	RepackConcurrently     *bool    `yaml:"repack_concurrently,omitempty"`
	RepackDiskMargin       float64  `yaml:"repack_disk_margin,omitempty"`
}

func ValidateJobObjects(engine string, d *DatabaseList, jobName string) error {
	if d == nil {
		return nil
	}
	if err := objects.Validate(engine, d.Objects, d.Options); err != nil {
		return fmt.Errorf("job %q %s", jobName, err.Error())
	}
	return nil
}

type StorageEntry struct {
	StorageProfile string
	Storage        *StorageConfig `yaml:"-"`
}

var storageBackendFields = map[string]bool{
	"backend": true, "bucket": true, "path": true, "endpoint": true,
	"region": true, "key_id": true, "key_secret": true, "account": true,
	"key": true, "url": true, "pass": true, "file_mode": true,
	"dir_mode": true, "user": true, "group": true, "tls": true,
}

func storageBackendField(key string) bool {
	return storageBackendFields[strings.ToLower(strings.TrimSpace(key))]
}

func ValidateStorageProfiles(j *JobConfig, profiles map[string]StorageConfig) error {
	if j == nil || len(j.StorageProfiles) == 0 {
		return nil
	}
	for i := range j.StorageProfiles {
		if j.StorageProfiles[i].StorageProfile == "" {
			return fmt.Errorf("job %q storage.profiles[%d]: missing storage_profile", j.Name, i)
		}
		if j.StorageProfiles[i].Storage == nil {
			if _, ok := profiles[j.StorageProfiles[i].StorageProfile]; !ok {
				return fmt.Errorf("job %q storage.profiles[%d]: storage profile %q not found", j.Name, i, j.StorageProfiles[i].StorageProfile)
			}
		}
	}
	switch j.UploadMode {
	case "", "sequential":
	case "parallel":
		return fmt.Errorf("job %q upload_mode %q is not supported yet (want sequential)", j.Name, j.UploadMode)
	default:
		return fmt.Errorf("job %q has unknown upload_mode %q (want sequential)", j.Name, j.UploadMode)
	}
	switch j.OnStorageFailure {
	case "", "continue", "abort":
	default:
		return fmt.Errorf("job %q has unknown on_storage_failure %q (want continue|abort)", j.Name, j.OnStorageFailure)
	}
	if _, err := license.RequireValidLicense(); err != nil {
		return fmt.Errorf("job %q multi-storage requires a Supporter license (not available in the Community edition): %s", j.Name, err)
	}
	return nil
}

type RetentionConfig struct {
	Last    *int   `yaml:"last,omitempty"`
	Within  string `yaml:"within,omitempty"`
	Hourly  *int   `yaml:"hourly,omitempty"`
	Daily   *int   `yaml:"daily,omitempty"`
	Weekly  *int   `yaml:"weekly,omitempty"`
	Monthly *int   `yaml:"monthly,omitempty"`
	Yearly  *int   `yaml:"yearly,omitempty"`
}

type SchemaOnly struct {
	All    bool
	Tables []string
}

type TableFilter struct {
	Include    []string   `yaml:"include"`
	Exclude    []string   `yaml:"exclude"`
	SchemaOnly SchemaOnly `yaml:"schema_only"`
}

func (f *TableFilter) ApplyNames(names ...string) (included, schemaOnly bool) {
	if f == nil {
		return true, false
	}
	for _, name := range names {
		if globMatchAny(f.Exclude, name) {
			return false, false
		}
	}
	if len(f.Include) > 0 {
		matched := false
		for _, name := range names {
			if globMatchAny(f.Include, name) {
				matched = true
				break
			}
		}
		if !matched {
			return false, false
		}
	}
	for _, name := range names {
		if f.SchemaOnly.Matches(name) {
			return true, true
		}
	}
	return true, false
}

func (f *TableFilter) Apply(table string) (included, schemaOnly bool) {
	if f == nil {
		return true, false
	}

	if globMatchAny(f.Exclude, table) {
		return false, false
	}

	if len(f.Include) > 0 && !globMatchAny(f.Include, table) {
		return false, false
	}
	return true, f.SchemaOnly.Matches(table)
}

func (m *MaintenanceConfig) DueOn(t time.Time) bool {
	if m == nil || m.Schedule == "" {
		return true
	}
	parts := strings.Fields(m.Schedule)
	if len(parts) != 5 {
		return true
	}
	dom := cronFieldMatch(parts[2], t.Day(), 1, 31)
	month := cronFieldMatch(parts[3], int(t.Month()), 1, 12)
	wd := cronFieldMatch(parts[4], int(t.Weekday()), 0, 6)
	if !month {
		return false
	}
	domRestricted := parts[2] != "*"
	wdRestricted := parts[4] != "*"
	if domRestricted && wdRestricted {
		return dom || wd
	}
	return dom && wd
}

func (b *BackupConfig) EffectiveStrategy() string {
	if b.Strategy != "" {
		return b.Strategy
	}
	if b.Type != "" {
		return b.Type
	}
	return "full"
}

func (d *DatabaseList) Excluded(name string) bool {
	if d == nil {
		return false
	}
	return globMatchAny(d.Exclude, name)
}

func (d *DatabaseList) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind != yaml.MappingNode {
		type raw DatabaseList
		var r raw
		if err := value.Decode(&r); err != nil {
			return err
		}
		*d = DatabaseList(r)
		return nil
	}
	for i := 0; i+1 < len(value.Content); i += 2 {
		k := value.Content[i].Value
		switch k {
		case "include", "exclude", "tables", "objects", "options":
		default:
			return fmt.Errorf("databases: unknown field %q (want include|exclude|tables|objects|options)", k)
		}
	}
	type raw DatabaseList
	var r raw
	if err := value.Decode(&r); err != nil {
		return err
	}
	*d = DatabaseList(r)
	return nil
}

func (p *DbProfile) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind != yaml.MappingNode {
		type raw DbProfile
		var r raw
		if err := value.Decode(&r); err != nil {
			return err
		}
		*p = DbProfile(r)
		return nil
	}
	for i := 0; i+1 < len(value.Content); i += 2 {
		k := value.Content[i].Value
		switch k {
		case "connection", "name", "include", "exclude", "tables", "objects", "options":
		default:
			return fmt.Errorf("profiles.databases: unknown field %q (want connection|name|include|exclude|tables|objects|options)", k)
		}
	}
	type raw DbProfile
	var r raw
	if err := value.Decode(&r); err != nil {
		return err
	}
	*p = DbProfile(r)
	return nil
}

func (s *SchemaOnly) Matches(table string) bool {
	if s == nil {
		return false
	}
	if s.All {
		return true
	}
	return globMatchAny(s.Tables, table)
}

func (a *ArchiveConfig) UnmarshalYAML(node *yaml.Node) error {
	type raw ArchiveConfig
	var r raw

	if node.Kind != yaml.MappingNode {
		return node.Decode(&r)
	}

	clone := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: make([]*yaml.Node, len(node.Content))}
	for i, n := range node.Content {
		cp := *n
		clone.Content[i] = &cp
	}
	for i := 0; i+1 < len(clone.Content); i += 2 {
		if clone.Content[i].Value == "storage" && clone.Content[i+1].Kind == yaml.ScalarNode {
			clone.Content[i+1] = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		}
	}
	if err := clone.Decode(&r); err != nil {
		return err
	}
	*a = ArchiveConfig(r)

	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == "storage" && node.Content[i+1].Kind == yaml.ScalarNode {
			a.StorageRef = node.Content[i+1].Value
		}
	}
	return nil
}

func (b *BackupConfig) UnmarshalYAML(value *yaml.Node) error {
	type raw BackupConfig
	var r raw
	if value.Kind != yaml.MappingNode {
		return value.Decode(&r)
	}
	clone := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: make([]*yaml.Node, len(value.Content))}
	for i, n := range value.Content {
		cp := *n
		clone.Content[i] = &cp
	}
	var unsets map[string]bool
	for i := 0; i+1 < len(clone.Content); i += 2 {
		val := clone.Content[i+1]
		if val.Kind == yaml.ScalarNode && val.Value == "unset" {
			if unsets == nil {
				unsets = make(map[string]bool)
			}
			unsets[clone.Content[i].Value] = true
			clone.Content[i+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
		}
	}
	if err := clone.Decode(&r); err != nil {
		return err
	}
	*b = BackupConfig(r)
	b.unsetKeys = unsets
	return nil
}

func (j *JobConfig) UnmarshalYAML(value *yaml.Node) error {
	type raw JobConfig
	var r raw

	if value.Kind != yaml.MappingNode {
		return value.Decode(&r)
	}

	clone := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: make([]*yaml.Node, len(value.Content))}
	for i, n := range value.Content {
		cp := *n
		clone.Content[i] = &cp
	}
	var unsets map[string]bool
	var backupRef, storageRef, archiveRef string
	var profileEntries []StorageEntry
	var hasStorageProfiles, hasStorageProfile bool
	for i := 0; i+1 < len(clone.Content); i += 2 {
		key := clone.Content[i].Value
		val := clone.Content[i+1]
		if key == "storages" {
			return fmt.Errorf("storages was renamed to storage: {profiles: [...]}")
		}
		if key == "storage" && val.Kind == yaml.MappingNode {
			var keys []string
			for j := 0; j+1 < len(val.Content); j += 2 {
				keys = append(keys, val.Content[j].Value)
			}
			hasProfiles := false
			for _, k := range keys {
				if k == "profiles" {
					hasProfiles = true
				}
			}
			if hasProfiles {
				if len(keys) > 1 {
					return fmt.Errorf("storage profiles list cannot be combined with other storage settings (use one)")
				}
				hasStorageProfiles = true
				if len(val.Content) != 2 || val.Content[1].Kind != yaml.SequenceNode {
					return fmt.Errorf("storage profiles must be a list of profile names")
				}
				for _, item := range val.Content[1].Content {
					switch item.Kind {
					case yaml.ScalarNode:
						if item.Tag != "!!str" {
							return fmt.Errorf("storage profiles list must contain profile names")
						}
						n := strings.TrimSpace(item.Value)
						if n == "" {
							return fmt.Errorf("storage profiles list must not contain empty names")
						}
						profileEntries = append(profileEntries, StorageEntry{StorageProfile: n})
					case yaml.MappingNode:
						for j := 0; j+1 < len(item.Content); j += 2 {
							if storageBackendField(item.Content[j].Value) {
								return fmt.Errorf("inline storage backends are not allowed in a storage profiles list (define a profiles.storage entry and reference it by name)")
							}
						}
						return fmt.Errorf("storage profiles list must contain profile names (e.g. - local-ssd)")
					default:
						return fmt.Errorf("storage profiles list must contain profile names")
					}
				}
				clone.Content[i+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
				continue
			}
		}
		if key == "storage_profile" {
			hasStorageProfile = true
		}
		if val.Kind != yaml.ScalarNode {
			continue
		}
		if val.Value == "unset" {
			if unsets == nil {
				unsets = make(map[string]bool)
			}
			unsets[key] = true
			clone.Content[i+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
			continue
		}
		if key == "split_db" {
			r.splitDBSet = true
		}
		if key == "backup" || key == "storage" || key == "archive" {
			clone.Content[i+1] = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			switch key {
			case "backup":
				backupRef = val.Value
			case "storage":
				storageRef = val.Value
			case "archive":
				archiveRef = val.Value
			}
		}
	}
	if hasStorageProfiles && hasStorageProfile {
		return fmt.Errorf("storage profiles list cannot be combined with storage_profile (use one)")
	}
	if err := clone.Decode(&r); err != nil {
		return err
	}
	*j = JobConfig(r)
	if profileEntries != nil {
		j.StorageProfiles = profileEntries
	}
	if backupRef != "" {
		j.BackupRef = backupRef
	}
	if storageRef != "" {
		j.StorageRef = storageRef
	}
	if archiveRef != "" {
		j.ArchiveRef = archiveRef
	}
	j.unsetKeys = unsets
	return nil
}

func (s *SchemaOnly) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.ScalarNode:
		var b bool
		if err := node.Decode(&b); err == nil {
			s.All = b
			return nil
		}
		var str string
		if err := node.Decode(&str); err == nil {
			s.Tables = []string{str}
			return nil
		}
		return fmt.Errorf("schema_only must be a boolean or a list of table names")
	case yaml.SequenceNode:
		var list []string
		if err := node.Decode(&list); err != nil {
			return err
		}
		for _, t := range list {
			if t == "*" {
				s.All = true
			} else {
				s.Tables = append(s.Tables, t)
			}
		}
		return nil
	}
	return fmt.Errorf("schema_only must be a boolean or a list of table names")
}

func (j *JobConfig) Validate() error {
	return j.ValidateWithEncryptionProfiles(nil)
}

func (j *JobConfig) ValidateWithEncryptionProfiles(profiles map[string]EncryptionConfig) error {
	if j.Name == "" {
		return fmt.Errorf("job has no name (every job needs a unique 'name' field)")
	}
	if j.Type == "" {
		return fmt.Errorf("job %q has no database type (set 'type' to mysql/postgres/mongodb/etc, or reference a 'database' profile)", j.Name)
	}
	if j.Encryption != "" {
		if prof, ok := profiles[j.Encryption]; ok {
			switch {
			case strings.EqualFold(prof.Type, "age") && prof.Passphrase != "" && len(prof.Recipients) > 0:
				return fmt.Errorf("job %q encryption profile %q sets both passphrase and recipients (use one)", j.Name, j.Encryption)
			case (strings.EqualFold(prof.Type, "gpg") || strings.EqualFold(prof.Type, "openpgp") || strings.EqualFold(prof.Type, "pgp")) && prof.Passphrase != "" && len(prof.Recipients) > 0:
				return fmt.Errorf("job %q encryption profile %q sets both passphrase and recipients (use one)", j.Name, j.Encryption)
			case strings.EqualFold(prof.Type, "openssl") && len(prof.Recipients) > 0:
				return fmt.Errorf("job %q encryption profile %q sets recipients, but openssl uses a passphrase only", j.Name, j.Encryption)
			case strings.EqualFold(prof.Type, "openssl") && prof.Passphrase == "":
				return fmt.Errorf("job %q encryption profile %q needs a passphrase for openssl", j.Name, j.Encryption)
			}
			switch prof.Type {
			case "", "none", "age", "gpg", "openpgp", "pgp", "openssl":

			default:
				return fmt.Errorf("job %q has unknown encryption type %q (want none|age|gpg|openssl)", j.Name, prof.Type)
			}
		} else {
			switch j.Encryption {
			case "", "none", "age", "gpg", "openpgp", "pgp", "openssl":

			default:
				return fmt.Errorf("job %q has unknown encryption type %q (want none|age|gpg|openssl)", j.Name, j.Encryption)
			}
		}
	}
	if j.Compression != nil && !j.unsetKey("compression") {
		switch strings.ToLower(j.Compression.Type) {
		case "", "none", "gz", "gzip", "bz", "bzip", "bzip2", "xz", "xzip", "zst", "zstd":

		default:
			return fmt.Errorf("job %q has unknown compression type %q (want none|gz|bz|xz|zstd)", j.Name, j.Compression.Type)
		}
	}
	if j.Schedule != nil {
		if err := j.Schedule.Validate(); err != nil {
			return fmt.Errorf("job %q schedule: %w", j.Name, err)
		}
		if err := j.Schedule.enforceCommunityLimits(); err != nil {
			return fmt.Errorf("job %q schedule: %w", j.Name, err)
		}
	}
	if j.Retention != nil && j.Retention.Within != "" {
		if err := validateRetentionWithin(j.Retention.Within); err != nil {
			return fmt.Errorf("job %q retention.within: %w", j.Name, err)
		}
	}
	if err := ValidateJobObjects(j.Type, j.Databases, j.Name); err != nil {
		return err
	}
	return nil
}

func resolveSecrets(job *JobConfig) error {
	for _, field := range []struct {
		name string
		dst  *string
	}{
		{name: "host", dst: &job.Host},
		{name: "user", dst: &job.User},
		{name: "pass", dst: &job.Pass},
	} {
		if err := resolveSecretField(field.dst, field.name); err != nil {
			return fmt.Errorf("job %q: %w", job.Name, err)
		}
	}
	if job.Storage != nil {
		if err := job.Storage.resolveSecrets(); err != nil {
			return fmt.Errorf("job %q storage: %w", job.Name, err)
		}
	}
	for i := range job.StorageProfiles {
		if job.StorageProfiles[i].Storage != nil {
			if err := job.StorageProfiles[i].Storage.resolveSecrets(); err != nil {
				return fmt.Errorf("job %q storage profile %d: %w", job.Name, i+1, err)
			}
		}
	}
	if job.Archive != nil && job.Archive.Storage != nil {
		if err := job.Archive.Storage.resolveSecrets(); err != nil {
			return fmt.Errorf("job %q archive storage: %w", job.Name, err)
		}
	}
	if job.TLS != nil {
		for _, field := range []struct {
			name string
			dst  *string
		}{
			{name: "tls.ca_file", dst: &job.TLS.CAFile},
			{name: "tls.cert_file", dst: &job.TLS.CertFile},
			{name: "tls.key_file", dst: &job.TLS.KeyFile},
		} {
			if err := resolveSecretField(field.dst, field.name); err != nil {
				return fmt.Errorf("job %q: %w", job.Name, err)
			}
		}
	}
	if err := resolveSecretField(&job.EncryptionIdentity, "encryption passphrase or identity"); err != nil {
		return fmt.Errorf("job %q: %w", job.Name, err)
	}
	for i := range job.EncryptionIdentities {
		if err := resolveSecretField(&job.EncryptionIdentities[i], fmt.Sprintf("encryption identity %d", i+1)); err != nil {
			return fmt.Errorf("job %q: %w", job.Name, err)
		}
	}
	return nil
}

func (a *ArchiveConfig) resolveStorage(c *Config) {
	if a == nil || a.StorageRef == "" {
		return
	}
	if c != nil && c.StorageProfiles != nil {
		if prof, ok := c.StorageProfiles[a.StorageRef]; ok {
			sp := prof
			a.Storage = &sp
		} else {
			fmt.Fprintf(os.Stderr, "WARN: archive storage profile %q not found\n", a.StorageRef)
			a.Storage = nil
		}
	} else {
		a.Storage = nil
	}
	a.StorageRef = ""
}

func (b *BackupConfig) unsetKey(key string) bool {
	return b != nil && b.unsetKeys != nil && b.unsetKeys[key]
}

func (j *JobConfig) unsetKey(key string) bool {
	return j != nil && j.unsetKeys != nil && j.unsetKeys[key]
}
