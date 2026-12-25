package installation

import (
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ReportPath is where the pbh of every machine of the installation reports what changed within a minute, and every 5 minutes else, signed (sign.go).
const ReportPath = "/v1/selfhost/installation/report"

// Report is one machine as its pbh sees it.
type Report struct {
	Version string `json:"version"`
	Address string `json:"address,omitempty"`
	// Nodes are the ids of the edge and relay it runs.
	Nodes []string `json:"nodes,omitempty"`
	// CPU and Files are percent of the machine's capacity; nil when not read.
	CPU             *int          `json:"cpu,omitempty"`
	Files           *int          `json:"files,omitempty"`
	MemoryUsedBytes uint64        `json:"memory_used_bytes"`
	MemoryBytes     uint64        `json:"memory_bytes"`
	Disks           []Disk        `json:"disks,omitempty"`
	Certificates    []Certificate `json:"certificates,omitempty"`
	// Backup is set on the database machine once backups are on.
	Backup *Backup `json:"backup,omitempty"`
	// Storage is set on the machine whose pbh runs the file storage.
	Storage *StorageUse `json:"storage,omitempty"`
	// StorageFolder is where that machine keeps the files: what its owner copies to back them up.
	StorageFolder string `json:"storage_folder,omitempty"`
}

// StorageUse is how much of its share of the disk the file storage uses. Over the share, it takes no new file.
type StorageUse struct {
	UsedBytes uint64 `json:"used_bytes"`
	Bytes     uint64 `json:"bytes"`
}

// Disk is one filesystem. Bytes leaves out what is kept for root, as df does.
type Disk struct {
	Path      string `json:"path"`
	UsedBytes uint64 `json:"used_bytes"`
	Bytes     uint64 `json:"bytes"`
}

// Certificate is one a Caddy of the machine holds.
type Certificate struct {
	Name      string    `json:"name"`
	IssuedAt  time.Time `json:"issued_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// BackupStateFile is where whatever backs the database up leaves what it found, after each backup and each check; pbh
// reports it unchanged. A check every few minutes keeps CheckedAt fresh: an old one is itself a problem.
const BackupStateFile = "/var/lib/paperboat/backup/state.json"

// Backup is the content of BackupStateFile. Problems is {check: what is wrong}, with the checks
// backup_archiver, backup_wal and backup_fresh.
type Backup struct {
	CheckedAt  time.Time         `json:"checked_at"`
	LastGoodAt *time.Time        `json:"last_good_at,omitempty"`
	FailedAt   *time.Time        `json:"failed_at,omitempty"`
	Message    string            `json:"message,omitempty"`
	Problems   map[string]string `json:"problems,omitempty"`
}

// ReportAnswer is what the server says back. Watch is set for a machine that runs the watcher and a server with mail.
type ReportAnswer struct {
	Watch *Watch `json:"watch,omitempty"`
}

// Watch is what a watcher needs to say that the server is silent: it keeps it, because then the server cannot be asked.
type Watch struct {
	Mail WatchMail `json:"mail"`
	To   []string  `json:"to"`
}

// WatchMail is the server's mail server.
type WatchMail struct {
	Host              string `json:"host"`
	Port              int    `json:"port"`
	Username          string `json:"username"`
	Password          string `json:"password"`
	IdempotencyHeader string `json:"idempotency_header,omitempty"`
	From              string `json:"from"`
}

// The bounds of a report.
const (
	MaxDisks        = 8
	MaxCertificates = 32
	maxNodes        = 8
	maxProblems     = 8
)

var (
	diskPath    = regexp.MustCompile(`^/[A-Za-z0-9_./-]{0,63}$`)
	problemName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
)

var address = regexp.MustCompile(`^[A-Za-z0-9.:-]{1,253}$`)

// ValidAddress reports whether s can be where a machine is reached: a host name or an IP address.
func ValidAddress(s string) bool { return address.MatchString(s) }

// text reports whether s is one line of at most limit bytes.
func text(s string, limit int) bool {
	return len(s) <= limit && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// Validate bounds a report received from a machine.
func (r Report) Validate() error {
	if !text(r.Version, 32) || r.Address != "" && !ValidAddress(r.Address) {
		return errors.New("the version or address is invalid")
	}
	if len(r.Nodes) > maxNodes || len(r.Disks) > MaxDisks || len(r.Certificates) > MaxCertificates {
		return errors.New("too many nodes, disks or certificates")
	}
	for _, id := range r.Nodes {
		if id == "" || !text(id, 128) {
			return errors.New("a node id is invalid")
		}
	}
	for _, p := range []*int{r.CPU, r.Files} {
		if p != nil && (*p < 0 || *p > 100) {
			return errors.New("usage must be between 0 and 100 percent")
		}
	}
	// 1<<60 keeps every count inside what the database and the panel hold.
	if r.MemoryUsedBytes > r.MemoryBytes || r.MemoryBytes > 1<<60 {
		return errors.New("the memory figures are invalid")
	}
	for _, d := range r.Disks {
		if !diskPath.MatchString(d.Path) || d.UsedBytes > d.Bytes || d.Bytes > 1<<60 {
			return errors.New("a disk is invalid")
		}
	}
	for _, c := range r.Certificates {
		if c.Name == "" || !text(c.Name, 255) || c.ExpiresAt.IsZero() {
			return errors.New("a certificate is invalid")
		}
	}
	if s := r.Storage; s != nil && (s.UsedBytes > s.Bytes || s.Bytes > 1<<60) {
		return errors.New("the file storage's figures are invalid")
	}
	if !text(r.StorageFolder, 255) {
		return errors.New("the file storage's folder is invalid")
	}
	return r.Backup.validate()
}

func (b *Backup) validate() error {
	if b == nil {
		return nil
	}
	if b.CheckedAt.IsZero() || !text(b.Message, 400) || len(b.Problems) > maxProblems {
		return errors.New("the backup reading is invalid")
	}
	for name, problem := range b.Problems {
		if !problemName.MatchString(name) || !text(problem, 300) {
			return errors.New("the backup reading is invalid")
		}
	}
	return nil
}
