package localapi

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
)

const (
	DiagnosticSnapshotSchemaV1 = "paperboat.diagnostics/v1"
	BugreportMarkerSchemaV1    = "paperboat.bugreport-marker/v1"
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
