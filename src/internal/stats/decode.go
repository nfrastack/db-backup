// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package stats

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// decode the payload for human review
type Decoded struct {
	SchemaVersion   int           `json:"schema_version"`
	InstanceID      string        `json:"instance_id"`
	Tool            string        `json:"tool"`
	Version         string        `json:"version"`
	ReportedAt      string        `json:"reported_at,omitempty"`
	PreviousVersion string        `json:"previous_version,omitempty"`
	Runtime         Runtime       `json:"runtime"`
	UptimeHours     int           `json:"uptime_hours"`
	JobCount        int           `json:"job_count"`
	Log             Log           `json:"log"`
	ImageVersion    string        `json:"image_version,omitempty"`
	Jobs            []Job         `json:"jobs"`
	Journal         *JournalUsage `json:"journal,omitempty"`
	Options         *OptionUsage  `json:"options,omitempty"`
}

type OptionUsage struct {
	Counts map[string]int `json:"counts"`
}

// decoded 4 digit runtime code
type Runtime struct {
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	Container bool   `json:"container"`
	Systemd   bool   `json:"systemd"`
}

// decoded 3 digit log options code
type Log struct {
	Level       string `json:"level"`
	Format      string `json:"format"`
	Destination string `json:"destination"`
}

// decoded 15 field job entry
// decoded journal usage block (see ReportBuilder.journalCode)
type JournalUsage struct {
	Enabled          bool   `json:"enabled"`
	Capture          string `json:"capture,omitempty"`
	Retention        string `json:"retention,omitempty"`
	HistoryRetention string `json:"history_retention,omitempty"`
	SizeKB           int64  `json:"size_kb,omitempty"`
}

type Job struct {
	Database         string   `json:"database"`
	Strategy         string   `json:"strategy"`
	Compression      string   `json:"compression"`
	CompressionLevel int      `json:"compression_level,omitempty"`
	Encryption       string   `json:"encryption"`
	EncryptionMode   string   `json:"encryption_mode"`
	Storage          string   `json:"storage"`
	Schedule         string   `json:"schedule"`
	Maintenance      bool     `json:"maintenance"`
	Archive          bool     `json:"archive"`
	Successes        int      `json:"successes"`
	Failures         int      `json:"failures"`
	RetentionTiers   string   `json:"retention_tiers,omitempty"`
	DurationMs       int64    `json:"duration_ms"`
	Pruned           int      `json:"pruned"`
	Archived         int      `json:"archived"`
	KB               int64    `json:"kb,omitempty"`
	RawKB            int64    `json:"raw_kb,omitempty"`
	Checksum         string   `json:"checksum,omitempty"`
	Servers          []string `json:"servers,omitempty"`
}

var (
	dbTypeNames = map[string]string{
		dbCouch:    "couchdb",
		dbInflux:   "influxdb",
		dbMSSQL:    "mssql",
		dbMariaDB:  "mariadb",
		dbMongo:    "mongodb",
		dbMySQL:    "mysql",
		dbPostgres: "postgresql",
		dbRedis:    "redis",
		dbSQLite:   "sqlite",
		dbOther:    "unknown engine",
	}
	strategyNames = map[string]string{
		stratFull:  "full",
		stratIncr:  "incremental",
		stratDiff:  "differential",
		stratOther: "unknown",
	}
	captureNames = map[string]string{
		capTrace: "trace",
		capDebug: "debug",
		capInfo:  "info",
		capWarn:  "warn",
		capError: "error",
		capNone:  "none",
		capOther: "unknown",
	}
	compressionNames = map[string]string{
		compNone:  "none",
		compGzip:  "gzip",
		compZstd:  "zstd",
		compXz:    "xz",
		compBz2:   "bzip2",
		compOther: "unknown",
	}
	checksumNames = map[string]string{
		csumNone:  "none",
		csumMD5:   "md5",
		csumSHA1:  "sha1",
		csumOther: "unknown",
	}
	encryptionNames = map[string]string{
		encNone:    "none",
		encAge:     "age",
		encOpenPGP: "openpgp",
		encOpenSSL: "openssl",
		encOther:   "unknown",
	}
	encryptionModeNames = map[string]string{
		encModeNone:       "none",
		encModeRecipients: "recipients",
		encModePassphrase: "passphrase",
		encModeIdentity:   "identity",
	}
	storageNames = map[string]string{
		storeFilesystem: "filesystem",
		storeS3:         "s3",
		storeAzure:      "azure",
		storeGCS:        "gcs",
		storeWebDAV:     "webdav",
		storeOther:      "unknown",
	}
	scheduleNames = map[string]string{
		schedManual:  "manual",
		schedHourly:  "hourly",
		schedDaily:   "daily",
		schedWeekly:  "weekly",
		schedMonthly: "monthly",
		schedCustom:  "custom",
	}
)

// expand every code to full name
func DecodePayload(payload string) (*Decoded, error) {
	d := &Decoded{}
	fields := strings.Fields(payload)
	if len(fields) == 0 {
		return nil, fmt.Errorf("empty payload")
	}
	seenSchema, seenTool := false, false
	for _, tok := range fields {
		before, after, ok := strings.Cut(tok, "=")
		if !ok {
			continue
		}
		key, val := before, after
		switch key {
		case "sv":
			d.SchemaVersion = atoiCode(val)
			seenSchema = true
		case "i":
			d.InstanceID = val
		case "t":
			d.Tool = toolName(val)
			seenTool = true
		case "v":
			d.Version = val
		case "d":
			d.ReportedAt = val
		case "p":
			d.PreviousVersion = val
		case "r":
			d.Runtime = decodeRuntime(val)
		case "u":
			d.UptimeHours = atoiCode(val)
		case "n":
			d.JobCount = atoiCode(val)
		case "l":
			d.Log = decodeLog(val)
		case "m":
			d.ImageVersion = val
		case "j":
			d.Jobs = decodeJobs(val)
		case "q":
			d.Journal = decodeJournalUsage(val)
		case "x":
			if counts, err := decodeOptionCounts(val); err == nil && len(counts) > 0 {
				d.Options = &OptionUsage{Counts: counts}
			}
		}
	}
	if !seenSchema || !seenTool {
		return nil, fmt.Errorf("not a usage-stats payload (missing schema version or tool id)")
	}
	return d, nil
}

// render it as json instead of text
func (d *Decoded) JSON() ([]byte, error) {
	return json.MarshalIndent(d, "", "  ")
}

// looks for most recent stats dump file in the statsdump path, or error out if path or no files do not exist
func LatestDump() (string, error) {
	dir := DumpDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("reading dump directory %s: %w", dir, err)
	}
	var best string
	var bestMod time.Time
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "stats-") || !strings.HasSuffix(name, ".nfrastat") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		path := filepath.Join(dir, name)
		if best == "" || info.ModTime().After(bestMod) {
			best, bestMod = path, info.ModTime()
		}
	}
	if best == "" {
		return "", fmt.Errorf("no stats dump files found in %s - run a job with usage stats enabled first", dir)
	}
	return best, nil
}

// render the payload
func (d *Decoded) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "schema_version    %d\n", d.SchemaVersion)
	fmt.Fprintf(&b, "instance_id       %s\n", d.InstanceID)
	fmt.Fprintf(&b, "tool              %s\n", d.Tool)
	fmt.Fprintf(&b, "version           %s\n", d.Version)
	if d.ReportedAt != "" {
		fmt.Fprintf(&b, "reported_at       %s\n", d.ReportedAt)
	}
	if d.PreviousVersion != "" {
		fmt.Fprintf(&b, "previous_version  %s\n", d.PreviousVersion)
	}
	fmt.Fprintf(&b, "os                %s_%s\n", d.Runtime.OS, d.Runtime.Arch)
	fmt.Fprintf(&b, "container         %t\n", d.Runtime.Container)
	fmt.Fprintf(&b, "systemd           %t\n", d.Runtime.Systemd)
	fmt.Fprintf(&b, "uptime_hours      %d\n", d.UptimeHours)
	fmt.Fprintf(&b, "log               level=%s format=%s destination=%s\n", d.Log.Level, d.Log.Format, d.Log.Destination)
	if d.ImageVersion != "" {
		fmt.Fprintf(&b, "image_version     %s\n", d.ImageVersion)
	}
	fmt.Fprintf(&b, "job_count         %d\n", d.JobCount)
	for i, j := range d.Jobs {
		fmt.Fprintf(&b, "job %d:\n", i+1)
		fmt.Fprintf(&b, "  database      %s\n", j.Database)
		fmt.Fprintf(&b, "  strategy      %s\n", j.Strategy)
		fmt.Fprintf(&b, "  compression   %s\n", compressionLabel(j))
		fmt.Fprintf(&b, "  encryption    %s (%s)\n", j.Encryption, j.EncryptionMode)
		fmt.Fprintf(&b, "  storage       %s\n", j.Storage)
		fmt.Fprintf(&b, "  schedule      %s\n", j.Schedule)
		fmt.Fprintf(&b, "  maintenance   %t\n", j.Maintenance)
		fmt.Fprintf(&b, "  archive       %t\n", j.Archive)
		fmt.Fprintf(&b, "  successes     %d\n", j.Successes)
		fmt.Fprintf(&b, "  failures      %d\n", j.Failures)
		if j.RetentionTiers != "" {
			fmt.Fprintf(&b, "  retention     %s\n", j.RetentionTiers)
		}
		if j.DurationMs > 0 {
			fmt.Fprintf(&b, "  duration      %s\n", time.Duration(j.DurationMs)*time.Millisecond)
		}
		if j.KB > 0 || j.RawKB > 0 {
			fmt.Fprintf(&b, "  size          %s (raw %s)\n", humanKB(j.KB), humanKB(j.RawKB))
		}
		if j.Checksum != "" {
			fmt.Fprintf(&b, "  checksum      %s\n", j.Checksum)
		}
		for _, s := range j.Servers {
			fmt.Fprintf(&b, "  server        %s\n", s)
		}
		if j.Pruned > 0 {
			fmt.Fprintf(&b, "  pruned        %d\n", j.Pruned)
		}
		if j.Archived > 0 {
			fmt.Fprintf(&b, "  archived      %d\n", j.Archived)
		}
	}
	if d.Journal != nil {
		fmt.Fprintf(&b, "journal       enabled=%t", d.Journal.Enabled)
		if d.Journal.Capture != "" {
			fmt.Fprintf(&b, " capture=%s", d.Journal.Capture)
		}
		if d.Journal.Retention != "" {
			fmt.Fprintf(&b, " retention=%s", d.Journal.Retention)
		}
		if d.Journal.HistoryRetention != "" {
			fmt.Fprintf(&b, " history_retention=%s", d.Journal.HistoryRetention)
		}
		if d.Journal.SizeKB > 0 {
			fmt.Fprintf(&b, " size=%s", humanKB(d.Journal.SizeKB))
		}
		fmt.Fprintln(&b)
	}
	return b.String()
}

func humanKB(kb int64) string {
	if kb <= 0 {
		return "0 KB"
	}
	const unit = 1024
	if kb < unit {
		return fmt.Sprintf("%d KB", kb)
	}
	div, exp := int64(unit), 0
	for n := kb / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(kb)/float64(div), "MGTP"[exp])
}

// compressionLabel renders type with its level ("zstd level 3"); the level
// is omitted for pre-sv=4 rows that never carried one.
func compressionLabel(j Job) string {
	if j.CompressionLevel > 0 {
		return fmt.Sprintf("%s level %d", j.Compression, j.CompressionLevel)
	}
	return j.Compression
}

// parse integers and return 0 on junk
func atoiCode(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// parse int64 and return 0 on junk
func atoiCode64(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

func decodeBool(code string) bool {
	return code == flagYes
}

func decodeJournalUsage(val string) *JournalUsage {
	parts := strings.Split(val, ":")
	for len(parts) < 5 {
		parts = append(parts, "")
	}
	size, _ := strconv.Atoi(parts[4])
	capture, ok := captureNames[parts[1]]
	if parts[1] != "" && !ok {
		capture = parts[1]
	}
	return &JournalUsage{
		Enabled:          decodeBool(parts[0]),
		Capture:          capture,
		Retention:        parts[2],
		HistoryRetention: parts[3],
		SizeKB:           int64(size),
	}
}

func decodeJobs(val string) []Job {
	var jobs []Job
	for entry := range strings.SplitSeq(val, "|") {
		f := strings.Split(entry, ":")
		if len(f) < 11 {
			continue
		}
		j := Job{
			Database:       decodeName(f[0], dbTypeNames),
			Strategy:       decodeName(f[1], strategyNames),
			Compression:    decodeName(f[2], compressionNames),
			Encryption:     decodeName(f[3], encryptionNames),
			EncryptionMode: decodeName(f[4], encryptionModeNames),
			Storage:        decodeName(f[5], storageNames),
			Schedule:       decodeName(f[6], scheduleNames),
			Maintenance:    decodeBool(f[7]),
			Archive:        decodeBool(f[8]),
			Successes:      atoiCode(f[9]),
			Failures:       atoiCode(f[10]),
		}
		if len(f) >= 12 {
			j.RetentionTiers = decodeTiers(f[11])
		}
		if len(f) >= 13 {
			j.DurationMs = atoiCode64(f[12])
		}
		if len(f) >= 14 {
			j.Pruned = atoiCode(f[13])
		}
		if len(f) >= 15 {
			j.Archived = atoiCode(f[14])
		}
		if len(f) >= 16 {
			j.KB = atoiCode64(f[15])
		}
		if len(f) >= 17 {
			j.RawKB = atoiCode64(f[16])
		}
		if len(f) >= 18 {
			j.Checksum = decodeName(f[17], checksumNames)
		}
		if len(f) >= 19 {
			j.CompressionLevel = atoiCode(f[18])
		}
		if len(f) >= 20 {
			j.Servers = decodeServers(f[19])
		}
		jobs = append(jobs, j)
	}
	return jobs
}

func decodeServers(field string) []string {
	var out []string
	for tok := range strings.SplitSeq(field, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		parts := strings.Split(tok, "/")
		if len(parts) != 3 {
			continue
		}
		out = append(out, decodeServerToken(parts[0], parts[1], parts[2]))
	}
	return out
}

func decodeServerToken(db, version, arch string) string {
	name := decodeName(db, dbTypeNames)
	switch arch {
	case archAmd64:
		arch = "amd64"
	case archArm64:
		arch = "arm64"
	case "0", "":
		arch = ""
	}
	if arch == "" {
		return name + " " + version
	}
	return name + " " + version + " " + arch
}

func decodeLog(code string) Log {
	l := Log{}
	if len(code) > 0 {
		switch string(code[0]) {
		case logLevelDebug:
			l.Level = "debug"
		case logLevelInfo:
			l.Level = "info"
		case logLevelWarn:
			l.Level = "warn"
		case logLevelError:
			l.Level = "error"
		}
	}
	if len(code) > 1 {
		switch string(code[1]) {
		case logFmtText:
			l.Format = "text"
		case logFmtJSON:
			l.Format = "json"
		}
	}
	if len(code) > 2 {
		switch string(code[2]) {
		case logDestConsole:
			l.Destination = "console"
		case logDestFile:
			l.Destination = "file"
		case logDestBoth:
			l.Destination = "both"
		}
	}
	return l
}

// further translate code to full name
func decodeName(code string, table map[string]string) string {
	if name, ok := table[code]; ok {
		return name
	}
	if code == "" {
		return "unknown"
	}
	return "unknown (" + code + ")"
}

func decodeRuntime(code string) Runtime {
	r := Runtime{}
	if len(code) > 0 {
		switch string(code[0]) {
		case osLinux:
			r.OS = "linux"
		case osWindows:
			r.OS = "windows"
		case osDarwin:
			r.OS = "darwin"
		case osFreeBSD:
			r.OS = "freebsd"
		case osOpenBSD:
			r.OS = "openbsd"
		}
	}
	if len(code) > 1 {
		switch string(code[1]) {
		case archAmd64:
			r.Arch = "amd64"
		case archArm64:
			r.Arch = "arm64"
		case archArm:
			r.Arch = "arm"
		}
	}
	if len(code) > 2 {
		r.Container = decodeBool(string(code[2]))
	}
	if len(code) > 3 {
		r.Systemd = decodeBool(string(code[3]))
	}
	return r
}

// retention tier mask to a readable list, eg "hourly,daily" or "" when none
func decodeTiers(mask string) string {
	if mask == "" || mask == "0" {
		return ""
	}
	tiers := []string{"hourly", "daily", "weekly", "monthly", "yearly"}
	var out []string
	for i := 0; i < len(mask) && i < len(tiers); i++ {
		if mask[i] == flagYes[0] {
			out = append(out, tiers[i])
		}
	}
	return strings.Join(out, ",")
}

func toolName(code string) string {
	switch code {
	case ToolDBBackup:
		return "db-backup"
	default:
		return "unknown tool (" + code + ")"
	}
}
