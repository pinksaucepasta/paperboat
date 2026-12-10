package localapi

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
)

const (
	DiagnosticSnapshotSchemaV1 = "paperboat.diagnostics/v1"
	BugreportMarkerSchemaV1    = "paperboat.bugreport-marker/v1"
	ReportingHandoffSchemaV1   = "paperboat.reporting-handoff/v1"
	// ReportingHandoffTimeout is the whole hand-off, dial included (the client's own timeout is the dial).
	ReportingHandoffTimeout = 250 * time.Millisecond
)

type DiagnosticSnapshot struct {
	PersistenceAvailable bool                `json:"persistence_available"`
	Schema               string              `json:"schema"`
	ObservedAt           time.Time           `json:"observed_at"`
	Recent               []diagnostics.Event `json:"recent"`
	DroppedRecords       uint64              `json:"dropped_records"`
	DroppedBytes         uint64              `json:"dropped_bytes"`
	FailedRecords        uint64              `json:"failed_records"`
}

func (s DiagnosticSnapshot) Validate() error {
	if s.Schema != DiagnosticSnapshotSchemaV1 || s.ObservedAt.IsZero() || s.ObservedAt.Location() != time.UTC || len(s.Recent) > diagnostics.MemoryCapacity {
		return ErrInvalidResponse
	}
	for _, event := range s.Recent {
		if event.Validate() != nil {
			return ErrInvalidResponse
		}
	}
	return nil
}

type BugreportMarker struct {
	Schema string `json:"schema"`
	Phase  string `json:"phase"`
}

func (m BugreportMarker) Validate() error {
	if m.Schema != BugreportMarkerSchemaV1 || m.Phase != "start" && m.Phase != "end" && m.Phase != "unexpected_cli_failure" && m.Phase != "process_panic" {
		return ErrInvalidResponse
	}
	return nil
}

// maxHandoffRequestBytes is the JSON body of a hand-off: the envelopes' base64 plus the frame.
// (base64 of n bytes is (n+2)/3*4, base64.StdEncoding.EncodedLen as a constant).
const maxHandoffRequestBytes = (errorreport.MaxHandoffBytes+2)/3*4 + 4<<10

// ReportingHandoff is what a short-lived CLI process gives the daemon at exit: the error-reporting envelopes it would
// have posted itself (POST /v1/reporting-handoff), so the process does not wait for the network.
type ReportingHandoff struct {
	Schema    string   `json:"schema"`
	Envelopes [][]byte `json:"envelopes"`
}

func (h ReportingHandoff) Validate() error {
	total := 0
	for _, envelope := range h.Envelopes {
		total += len(envelope)
	}
	if h.Schema != ReportingHandoffSchemaV1 || len(h.Envelopes) == 0 || len(h.Envelopes) > errorreport.MaxHandoffEnvelopes || total > errorreport.MaxHandoffBytes {
		return ErrInvalidResponse
	}
	return nil
}

// reportingHandoffSink is the DiagnosticService part behind /v1/reporting-handoff.
type reportingHandoffSink interface {
	AcceptReports(envelopes [][]byte) error
}

// reportingDropsSource is the DiagnosticService part behind /v1/reporting-drops. The counts are their own route, not
// a snapshot field: clients refuse a snapshot with a field they do not know.
type reportingDropsSource interface {
	ReportingDrops(context.Context) (procdiag.Report, error)
}

type DiagnosticService interface {
	Diagnostics(context.Context) (DiagnosticSnapshot, error)
	RecordBugreportMarker(context.Context, string) error
	CreateBugreport(context.Context) (diagnostics.Bundle, error)
}
