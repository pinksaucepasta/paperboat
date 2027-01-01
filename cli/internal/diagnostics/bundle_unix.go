package diagnostics

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/cli/internal/anonymize"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
	"github.com/pinksaucepasta/paperboat/shared/redact"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

const (
	BundleSchemaV1     = "paperboat.diagnostic-bundle/v1"
	MaximumBundleBytes = 25 << 20
	maximumEventExport = 20 << 20
	maximumStatusBytes = 1 << 20
	// maximumProfileExport bounds all profiles of one bundle together.
	maximumProfileExport = 4 << 20
)

type BundleConfig struct {
	// ServiceFailures is the failure records the machine's service answered with.
	ServiceFailures []byte
	// MenuLog is the menu bar app's log; "" leaves it out.
	MenuLog   string
	Directory string
	OwnerSID  string
	OwnerUID  int
	Recorder  *Recorder
	Status    json.RawMessage
	Clock     func() time.Time
	// Profiles are the running services' sanitized profiles, and Drops their dropped-report counts.
	Profiles []procdiag.Collected
	Drops    *procdiag.Report
	// RenamePeers replaces peers' names wherever they appear in the bundle's text; nil keeps them.
	RenamePeers func(string) string
}

type Bundle struct {
	Schema      string    `json:"schema"`
	Correlation string    `json:"correlation"`
	CreatedAt   time.Time `json:"created_at"`
	Path        string    `json:"path"`
	Bytes       int64     `json:"bytes"`
	Categories  []string  `json:"categories"`
	// FailureReferences are the support references of the failure records in the bundle (failureReferences).
	FailureReferences []string `json:"failure_references,omitempty"`
}

func (b Bundle) Validate() error {
	if b.Schema != BundleSchemaV1 || !supportref.Valid(b.Correlation) || b.CreatedAt.IsZero() || b.CreatedAt.Location() != time.UTC || !filepath.IsAbs(b.Path) || filepath.Clean(b.Path) != b.Path || b.Bytes <= 0 || b.Bytes > MaximumBundleBytes || len(b.Categories) != 4 {
		return ErrInvalid
	}
	if len(b.FailureReferences) > MaximumBundleFailureReferences {
		return ErrInvalid
	}
	for _, reference := range b.FailureReferences {
		if !supportref.Valid(reference) {
			return ErrInvalid
		}
	}
	want := []string{"manifest", "recent_events", "redacted_events", "status"}
	for index := range want {
		if b.Categories[index] != want[index] {
			return ErrInvalid
		}
	}
	return nil
}

type bundleManifest struct {
	PersistentFlushSucceeded  bool      `json:"persistent_flush_succeeded"`
	PersistentEventsAvailable bool      `json:"persistent_events_available"`
	PersistenceError          string    `json:"persistence_error,omitempty"`
	PersistenceAvailable      bool      `json:"persistence_available"`
	FailedRecords             uint64    `json:"failed_records"`
	Schema                    string    `json:"schema"`
	Correlation               string    `json:"correlation"`
	CreatedAt                 time.Time `json:"created_at"`
	Categories                []string  `json:"categories"`
	DroppedRecords            uint64    `json:"dropped_records"`
	DroppedBytes              uint64    `json:"dropped_bytes"`
	// ReportingDrops and Profiles are part of the status category: the running services' state.
	ReportingDrops *procdiag.Report  `json:"reporting_drops,omitempty"`
	Profiles       []manifestProfile `json:"profiles,omitempty"`
}

type manifestProfile struct {
	Process     string `json:"process"`
	Name        string `json:"name"`
	Bytes       int    `json:"bytes"`
	Truncated   bool   `json:"truncated,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
}

type archiveEntry struct {
	name string
	data []byte
}

// profileEntries lays out the profiles within maximumProfileExport; what does not fit is cut at a line.
func profileEntries(profiles []procdiag.Collected) ([]archiveEntry, []manifestProfile) {
	var entries []archiveEntry
	var listed []manifestProfile
	remaining := maximumProfileExport
	for _, collected := range profiles {
		item := manifestProfile{Process: collected.Process, Name: collected.Profile.Name, Unavailable: collected.Missing}
		if !collected.Missing {
			text, truncated := procdiag.Sanitize(collected.Profile.Text, min(remaining, procdiag.MaximumProfileBytes))
			remaining -= len(text)
			item.Bytes, item.Truncated = len(text), truncated || collected.Profile.Truncated
			entries = append(entries, archiveEntry{name: "profiles/" + collected.Process + "-" + collected.Profile.Name + ".txt", data: text})
		}
		listed = append(listed, item)
	}
	return entries, listed
}

// anonymizeEntries rewrites every entry before it is written. Every bundle can be uploaded, so there is no
// unanonymized one. One redactor serves the whole bundle: a value has the same placeholder in every entry.
func anonymizeEntries(entries []archiveEntry, status json.RawMessage, renamePeers func(string) string) []archiveEntry {
	redactor := anonymize.NewRedactor(buildinfo.DefaultServerURL)
	redactor.RenamePeers(renamePeers)
	// A bare domain is only recognized once it is known: take the ones the status names in its own field.
	var named struct {
		SSHDomain  string   `json:"ssh_domain"`
		SSHEndings []string `json:"ssh_endings"`
		Domains    []struct {
			Name string `json:"name"`
		} `json:"machine_domains"`
	}
	if json.Unmarshal(status, &named) == nil {
		domains := append(named.SSHEndings, named.SSHDomain)
		for _, domain := range named.Domains {
			domains = append(domains, domain.Name)
		}
		for _, domain := range domains {
			if domain != "" {
				redactor.AddDomain(domain)
			}
		}
	}
	result := make([]archiveEntry, len(entries))
	for i, entry := range entries {
		if strings.HasSuffix(entry.name, ".txt") {
			result[i] = archiveEntry{entry.name, redactor.Text(entry.data)}
		} else {
			result[i] = archiveEntry{entry.name, redactor.JSON(entry.data)}
		}
	}
	return result
}

// writeArchive zips the entries within MaximumBundleBytes.
func writeArchive(entries []archiveEntry) ([]byte, error) {
	var output boundedBundleBuffer
	archive := zip.NewWriter(&output)
	for _, entry := range entries {
		writer, err := archive.CreateHeader(&zip.FileHeader{Name: entry.name, Method: zip.Deflate})
		if err != nil {
			return nil, err
		}
		if _, err := writer.Write(entry.data); err != nil {
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	if output.err != nil || output.Len() == 0 || output.Len() > MaximumBundleBytes {
		return nil, ErrInvalid
	}
	return output.Bytes(), nil
}

func CreateBundle(ctx context.Context, config BundleConfig) (Bundle, error) {
	if ctx == nil || config.Recorder == nil || !filepath.IsAbs(config.Directory) || filepath.Clean(config.Directory) != config.Directory || len(config.Status) == 0 || len(config.Status) > maximumStatusBytes || !json.Valid(config.Status) {
		return Bundle{}, ErrInvalid
	}
	owner, err := resolveDiagnosticOwner(DiskConfig{OwnerUID: config.OwnerUID, OwnerSID: config.OwnerSID})
	if err != nil {
		return Bundle{}, err
	}
	if config.Clock == nil {
		config.Clock = time.Now
	}
	if err := ensureDiagnosticDirectory(config.Directory, owner); err != nil {
		return Bundle{}, err
	}
	// The command's own support reference, so the bundle, the recording's traces and the printed reference are one value.
	correlation := supportref.FromContext(ctx)
	if !supportref.Valid(correlation) {
		var err error
		if correlation, err = newCorrelation(); err != nil {
			return Bundle{}, err
		}
	}
	createdAt := config.Clock().UTC()
	flushErr := config.Recorder.Flush(ctx)
	if err := ctx.Err(); err != nil {
		return Bundle{}, err
	}
	var events []byte
	var readErr error
	if config.Recorder.disk != nil {
		events, readErr = config.Recorder.ReadDiskTail(ctx, maximumEventExport)
	}
	if err := ctx.Err(); err != nil {
		return Bundle{}, err
	}
	// Storage failure must not prevent exporting the bounded memory evidence.
	// The manifest exposes missing persistence rather than implying completeness.
	persistenceError := ""
	storageErr := flushErr
	if readErr != nil {
		storageErr = readErr
	}
	if storageErr != nil {
		persistenceError = errorreport.ProjectFault(ctx, "pb", "bugreport", "diagnostic_storage", "diagnostic_storage_unavailable", storageErr).Cause
	}
	recentEvents := config.Recorder.Recent()
	recent, err := marshalEvents(recentEvents)
	if err != nil {
		return Bundle{}, err
	}
	categories := []string{"manifest", "recent_events", "redacted_events", "status"}
	stats := config.Recorder.Stats()
	described := bundleManifest{PersistentFlushSucceeded: config.Recorder.disk != nil && flushErr == nil, PersistentEventsAvailable: config.Recorder.disk != nil && readErr == nil, PersistenceError: persistenceError, Schema: BundleSchemaV1, Correlation: correlation, CreatedAt: createdAt, Categories: categories, PersistenceAvailable: stats.PersistenceAvailable, FailedRecords: stats.FailedRecords, DroppedRecords: stats.DroppedRecords, DroppedBytes: stats.DroppedBytes, ReportingDrops: config.Drops}
	service := validEvents(config.ServiceFailures)
	build := func(profiles []procdiag.Collected) ([]byte, error) {
		extra, listed := profileEntries(profiles)
		if len(service) > 0 {
			extra = append(extra, archiveEntry{name: "service-events.ndjson", data: service})
		}
		if menu := menuLogTail(config.MenuLog); menu != nil {
			extra = append(extra, archiveEntry{name: "menu.log.txt", data: menu})
		}
		described.Profiles = listed
		manifest, err := json.Marshal(described)
		if err != nil {
			return nil, err
		}
		return writeArchive(anonymizeEntries(append([]archiveEntry{{"manifest.json", append(manifest, '\n')}, {"recent-events.ndjson", recent}, {"events.ndjson", events}, {"status.json", append(bytes.TrimSpace(config.Status), '\n')}}, extra...), config.Status, config.RenamePeers))
	}
	output, err := build(config.Profiles)
	if err != nil && len(config.Profiles) > 0 {
		// The events matter more than the profiles: a bundle too large with them is written without.
		output, err = build(nil)
	}
	if err != nil {
		return Bundle{}, err
	}
	finalPath := filepath.Join(config.Directory, "bugreport-"+correlation+".zip")
	if err := writeDiagnosticAtomic(finalPath, output, owner); err != nil {
		return Bundle{}, err
	}
	info, err := verifiedDiagnosticFile(finalPath, owner)
	if err != nil || info.Size() != int64(len(output)) || info.Size() > MaximumBundleBytes {
		_ = removeDiagnosticFile(finalPath, owner)
		return Bundle{}, ErrInvalid
	}
	return Bundle{Schema: BundleSchemaV1, Correlation: correlation, CreatedAt: createdAt, Path: finalPath, Bytes: info.Size(), Categories: categories,
		FailureReferences: failureReferences(append(service, events...), recentEvents)}, nil
}

type boundedBundleBuffer struct {
	buf bytes.Buffer // not embedded: its ReadFrom (io.Copy, os/exec) would bypass Write's bound
	err error
}

func (b *boundedBundleBuffer) Write(value []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	if len(value) > MaximumBundleBytes-b.buf.Len() {
		b.err = ErrInvalid
		return 0, b.err
	}
	return b.buf.Write(value)
}

func (b *boundedBundleBuffer) Bytes() []byte { return b.buf.Bytes() }
func (b *boundedBundleBuffer) Len() int      { return b.buf.Len() }

func marshalEvents(events []Event) ([]byte, error) {
	var result bytes.Buffer
	for _, event := range events {
		if event.Validate() != nil {
			return nil, ErrInvalid
		}
		encoded, err := json.Marshal(event)
		if err != nil || result.Len()+len(encoded)+1 > MaximumRecordBytes*MemoryCapacity {
			return nil, ErrInvalid
		}
		result.Write(encoded)
		result.WriteByte('\n')
	}
	return result.Bytes(), nil
}

func newCorrelation() (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return "support_" + id.String(), nil
}

const maximumMenuLog = 16 << 10

// menuLogTail is the last lines of the menu bar app's log, each reduced to the programs' own words after its time.
func menuLogTail(path string) []byte {
	if path == "" {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	data, err := io.ReadAll(io.NewSectionReader(file, max(0, info.Size()-maximumMenuLog), maximumMenuLog))
	if err != nil {
		return nil
	}
	var result bytes.Buffer
	for _, line := range strings.Split(string(data), "\n") {
		at := ""
		if len(line) > 20 {
			if _, err := time.Parse("2006/01/02 15:04:05 ", line[:20]); err == nil {
				at, line = line[:20], line[20:]
			}
		}
		if text := redact.ErrorText(line); text != "" {
			result.WriteString(at + text + "\n")
		}
	}
	return result.Bytes()
}

// MenuLogPath is where the menu bar app of this account keeps its log.
func MenuLogPath() string {
	//paperboat:allow-source-policy raw-user-path owner=menubar reason=reads-the-menu-bar-app-log
	directory, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(directory, "Paperboat", "menu.log")
}

// validEvents is the records of data that are events: what another process sent enters a bundle only as such.
func validEvents(data []byte) []byte {
	var result bytes.Buffer
	for _, line := range bytes.Split(data, []byte("\n")) {
		var event Event
		if len(line) == 0 || json.Unmarshal(line, &event) != nil || event.Validate() != nil {
			continue
		}
		if encoded, err := json.Marshal(event); err == nil {
			result.Write(append(encoded, '\n'))
		}
	}
	return result.Bytes()
}
