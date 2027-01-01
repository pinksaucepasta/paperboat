// Package procdiag is what a running Paperboat service tells a support bundle and `pb status --json` about itself:
// sanitized goroutine, heap, mutex and block profiles, and how many reports it dropped since it started. It travels
// only over the local channels the services already have (local API, hostd socket, the worker's owner-only loopback
// route). The profiles are in text form, which can be held to the bundle's rules line by line; the binary form carries
// full build paths in its string table.
package procdiag

import (
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// Process names, as the bundle and the status report use them.
const (
	ProcessDaemon = "daemon"
	ProcessHostd  = "hostd"
	ProcessWorker = "worker"
)

// ItemDrops asks a process for its drop counts and ItemVersion for the release it is running; every other item is a
// profile name. A process from before ItemVersion refuses it.
const (
	ItemDrops   = "drops"
	ItemVersion = "version"
	// ItemFailures is the newest warnings and errors the process recorded, as diagnostic events. Only paperboatd is asked,
	// on its admin socket, so a peer cannot ask for it.
	ItemFailures = "failures"
)

const maximumVersionBytes = 128

// Profiles are the profiles a process can be asked for.
var Profiles = []string{"goroutine", "heap", "mutex", "block"}

var ErrInvalid = errors.New("invalid process diagnostic")

// Drops counts what one process did not deliver since it started, so a quiet error tracker can be told apart from
// dropped reports. ExportHTTPFailures counts failed send attempts. The SDK's own full send queue is not observable.
type Drops struct {
	ReportingEnabled    bool   `json:"reporting_enabled"`
	DiagnosticLogQueue  uint64 `json:"diagnostic_log_queue"`
	ErrorsFloodLimited  uint64 `json:"errors_flood_limited"`
	ErrorsRateLimited   uint64 `json:"errors_rate_limited"`
	LogsRateLimited     uint64 `json:"logs_rate_limited"`
	MetricsRateLimited  uint64 `json:"metrics_rate_limited"`
	TracesRateLimited   uint64 `json:"traces_rate_limited"`
	MetricSnapshots     uint64 `json:"metric_snapshots"`
	ShutdownSubmissions uint64 `json:"shutdown_submissions"`
	ExportHTTPFailures  uint64 `json:"export_http_failures"`
	// ExportRefused is why the tracker last refused an export ("429:error_usage_exceeded"); empty when it did not.
	ExportRefused string `json:"export_refused,omitempty"`
}

// Report is the drop counts by process; a process that is not running or did not answer is absent.
type Report struct {
	Daemon *Drops `json:"daemon,omitempty"`
	Hostd  *Drops `json:"hostd,omitempty"`
	Worker *Drops `json:"worker,omitempty"`
}

// Set records the counts of one process.
func (r *Report) Set(process string, drops *Drops) {
	switch process {
	case ProcessDaemon:
		r.Daemon = drops
	case ProcessHostd:
		r.Hostd = drops
	case ProcessWorker:
		r.Worker = drops
	}
}

// LocalDrops is this process's drop counts.
func LocalDrops() Drops {
	reporter := errorreport.Current()
	signals := reporter.Dropped()
	return Drops{
		ReportingEnabled:    reporter.Enabled(),
		DiagnosticLogQueue:  diagnosticlog.Dropped(),
		ErrorsFloodLimited:  reporter.ErrorsFloodLimited(),
		ErrorsRateLimited:   reporter.ErrorsRateLimited(),
		LogsRateLimited:     signals[0],
		MetricsRateLimited:  signals[1],
		TracesRateLimited:   signals[2],
		MetricSnapshots:     reporter.SnapshotDropped(),
		ShutdownSubmissions: reporter.SDKSubmissionsDropped(),
		ExportHTTPFailures:  reporter.SDKHTTPFailures(),
		ExportRefused:       reporter.ExportRefusal(),
	}
}

// Answer is one item from one process. Data is the gzip of a sanitized profile and is small enough, JSON encoded, for
// one hostd lifecycle frame.
type Answer struct {
	Data      []byte `json:"data,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Drops     *Drops `json:"drops,omitempty"`
	Version   string `json:"version,omitempty"`
}

// Valid reports whether the answer has a bounded shape.
func (a Answer) Valid() bool {
	if len(a.Version) > maximumVersionBytes || a.Version != "" && (len(a.Data) > 0 || a.Drops != nil) {
		return false
	}
	return len(a.Data) <= MaximumPackedBytes && (len(a.Data) == 0 || a.Drops == nil)
}

// ValidItem reports whether item can be asked for.
func ValidItem(item string) bool {
	return item == ItemDrops || item == ItemVersion || validProfile(item)
}

// Local answers for this process.
func Local(item string) (Answer, error) {
	if item == ItemVersion {
		return Answer{Version: buildinfo.Version}, nil
	}
	if item == ItemDrops {
		drops := LocalDrops()
		return Answer{Drops: &drops}, nil
	}
	if item == ItemFailures {
		return localFailures()
	}
	profile, err := Collect(item)
	if err != nil {
		return Answer{}, err
	}
	return pack(profile)
}
