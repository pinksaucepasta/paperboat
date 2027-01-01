//go:build windows

package localdaemon

import (
	"context"
	"path/filepath"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

type diagnosticService struct {
	recorder *diagnostics.Recorder
	// snapshots is the daemon's snapshot source, so the bug report shows what pb status shows.
	snapshots interface {
		Snapshot(context.Context) (localapi.Snapshot, error)
	}
	stateRoot string
	// peer reaches hostd and the worker for their profiles and drop counts; nil when this build has no way to.
	peer     procdiag.Peer
	ownerSID string
	clock    func() time.Time
}

func (s *diagnosticService) Diagnostics(context.Context) (localapi.DiagnosticSnapshot, error) {
	stats := s.recorder.Stats()
	return localapi.DiagnosticSnapshot{
		Schema:               localapi.DiagnosticSnapshotSchemaV1,
		ObservedAt:           s.clock().UTC(),
		Recent:               s.recorder.Recent(),
		DroppedRecords:       stats.DroppedRecords,
		DroppedBytes:         stats.DroppedBytes,
		FailedRecords:        stats.FailedRecords,
		PersistenceAvailable: stats.PersistenceAvailable,
	}, nil
}

func (s *diagnosticService) RecordBugreportMarker(ctx context.Context, phase string) error {
	if phase == "unexpected_cli_failure" || phase == "process_panic" {
		return s.recorder.RecordWithSupportReference("cli", phase, "error", supportref.FromContext(ctx), nil)
	}
	return s.recorder.RecordWithSupportReference("bugreport", "reproduction_marker", "info", supportref.FromContext(ctx), map[string]string{"phase": phase})
}

// ReportingDrops is what this machine's services dropped since each started.
func (s *diagnosticService) ReportingDrops(ctx context.Context) (procdiag.Report, error) {
	return procdiag.GatherDrops(ctx, s.peer), nil
}

func (s *diagnosticService) CreateBugreport(ctx context.Context) (diagnostics.Bundle, error) {
	snapshot, err := s.snapshots.Snapshot(ctx)
	if err != nil {
		return diagnostics.Bundle{}, err
	}
	status, err := bugreportStatus(snapshot)
	if err != nil {
		return diagnostics.Bundle{}, err
	}
	drops := procdiag.GatherDrops(ctx, s.peer)
	return diagnostics.CreateBundle(ctx, diagnostics.BundleConfig{
		MenuLog:         diagnostics.MenuLogPath(),
		ServiceFailures: procdiag.GatherFailures(ctx, adminapi.Failures),
		Drops:           &drops,
		Profiles:        procdiag.GatherProfiles(ctx, s.peer),
		Directory:       filepath.Join(s.stateRoot, "bugreports"),
		OwnerSID:        s.ownerSID,
		OwnerUID:        -1,
		Recorder:        s.recorder,
		Status:          status,
		Clock:           s.clock,
		// Event values and doctor reasons name peers too.
		RenamePeers: peerAliasRenamer(snapshot.Machines),
	})
}
