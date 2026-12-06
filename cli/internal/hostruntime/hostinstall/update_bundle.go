//go:build linux || darwin || windows

package hostinstall

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/selfupdate"
	"github.com/theupdateframework/go-tuf/v2/metadata"
)

// ResolveUpdateBundle must run in the trusted privileged installer with the
// existing native update lock held. Receiver state is derived from native layout.
func ResolveUpdateBundle(ctx context.Context, request Request, updateState string) (Request, func(), error) {
	noop := func() {}
	if request.UpdateBundle == "" {
		return request, noop, nil
	}
	if !filepath.IsAbs(request.UpdateBundle) || filepath.Clean(request.UpdateBundle) != request.UpdateBundle {
		return Request{}, noop, ErrInvalidRequest
	}
	if err := secureUpdateState(updateState, request); err != nil {
		return Request{}, noop, err
	}
	staging, err := os.MkdirTemp(updateState, ".supplied-bundle-")
	if err != nil {
		return Request{}, noop, err
	}
	cleanup := func() { os.RemoveAll(staging) }
	repository, err := buildinfo.ReleaseRepository()
	if err != nil {
		cleanup()
		return Request{}, noop, err
	}
	verified, err := bootstrap.ImportUpdateBundle(ctx, repository, filepath.Join(updateState, "tuf", "index"), request.UpdateBundle, staging, time.Now())
	if err != nil {
		cleanup()
		if bundleProofFailure(err) {
			return Request{}, noop, ErrUpdateVerificationFailed
		}
		return Request{}, noop, err
	}
	if !verified.Index.AvailableForNewInstall(time.Now()) {
		cleanup()
		return Request{}, noop, ErrUpdateVerificationFailed
	}
	executable := verified.ArtifactPath

	source, err := installsource.InspectBuild(executable, verified.Index.Version)
	if err != nil {
		cleanup()
		return Request{}, noop, errors.Join(bootstrap.ErrArtifactMismatch, err)
	}
	source.Distribution = installsource.Official
	source.AutomaticUpdates = true
	request.Executable, request.Source = executable, source
	request.Artifact = bootstrap.ArtifactTarget{Schema: bootstrap.ArtifactTargetSchemaV1, Kind: bootstrap.ArtifactKindPB, Version: source.Version, Platform: source.Platform, Architecture: source.Architecture, RepositoryURL: repository, TargetPath: verified.Index.Targets[0].TargetPath}
	request.UpdateBundle = ""
	return request, cleanup, nil
}

// PrepareSuppliedMaintenance protects admitted mutations and ordinary protected
// workloads before an enrolled installation stops any service. Force is explicit.
// ownerSID is the Windows account hostd runs as ("" on Unix).
func PrepareSuppliedMaintenance(ctx context.Context, socket, tokenFile string, force bool, ownerSID string) (func(), error) {
	abort, err := prepareMaintenance(ctx, socket, tokenFile, force, 35*time.Second, ownerSID)
	if err != nil {
		return nil, err
	}
	return func() { _ = abort() }, nil
}

// MaintenanceBusyTimeoutError means running work did not finish within the wait before an update
// stopped anything. It is the busy refusal (ErrMaintenanceBusy) and carries the timeout that ended
// the wait; nothing was changed, so callers may report it as a plain refusal.
type MaintenanceBusyTimeoutError struct{ Cause error }

func (e *MaintenanceBusyTimeoutError) Error() string { return hostdproto.ErrMaintenanceBusy.Error() }
func (e *MaintenanceBusyTimeoutError) Unwrap() []error {
	return []error{hostdproto.ErrMaintenanceBusy, e.Cause}
}

func prepareMaintenance(ctx context.Context, socket, tokenFile string, force bool, timeout time.Duration, ownerSID string) (func() error, error) {
	client, err := hostdTokenClient(socket, tokenFile, timeout, ownerSID)
	if err != nil {
		return nil, err
	}
	if err = client.PrepareMaintenance(ctx, force); err != nil {
		// Waiting for running finite work is bounded by timeout. Running out
		// of that wait is the busy outcome, not a failed installation step.
		if ctx.Err() == nil && (errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) || timeoutError(err)) {
			return nil, &MaintenanceBusyTimeoutError{Cause: err}
		}
		return nil, err
	}
	return func() error {
		recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return client.AbortMaintenance(recovery)
	}, nil
}

func bundleProofFailure(err error) bool {
	for n := 0; err != nil && n < 16; n++ {
		if _, joined := err.(interface{ Unwrap() []error }); joined {
			return false
		}
		if err == bootstrap.ErrArtifactMismatch || err == bootstrap.ErrArtifactTarget || err == tar.ErrHeader || err == io.ErrUnexpectedEOF {
			return true
		}
		switch err.(type) {
		case *metadata.ErrRepository, *metadata.ErrUnsignedMetadata, *metadata.ErrBadVersionNumber, *metadata.ErrEqualVersionNumber, *metadata.ErrExpiredMetadata, *metadata.ErrLengthOrHashMismatch, *metadata.ErrDownloadLengthMismatch, *metadata.ErrDownloadHTTP, *metadata.ErrValue, *metadata.ErrType:
			return true
		}
		wrapped, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = wrapped.Unwrap()
	}
	return false
}

func timeoutError(err error) bool {
	var timeout interface{ Timeout() bool }
	return errors.As(err, &timeout) && timeout.Timeout()
}

// ReplaceBundleSource decides what a verified signed bundle may replace, under the install lock. The bundle keeps the
// automatic-update preference of the installation it replaces (resolving a bundle defaults it on), and an install whose
// enrollment is pending is never replaced by an older official release: a still-eligible signed release must not
// roll back the slot the enrollment commit will verify.
func ReplaceBundleSource(previous installsource.Source, previousPending bool, candidate installsource.Source) (installsource.Source, error) {
	if previousPending && previous.Distribution == installsource.Official {
		order, err := selfupdate.CompareVersions(candidate.Version, previous.Version)
		if err != nil || order < 0 {
			return installsource.Source{}, hostInstallFailure("the signed release "+candidate.Version+" is older than the installed "+previous.Version+"; nothing was changed", ErrInvalidRequest)
		}
	}
	// A custom build has automatic updates off by rule; moving to a signed release turns them on.
	if previous.Distribution == installsource.Official {
		candidate.AutomaticUpdates = previous.AutomaticUpdates
	}
	return candidate, nil
}

// sameCommittedArtifact compares the executable and its provenance, not the update policy: a
// paired bundle update records the policy itself (ReplaceBundleSource) while the client cannot
// know it, so a differing policy alone made a finished update report an unconfirmed commit.
func sameCommittedArtifact(recorded, requested installsource.Source) bool {
	return recorded.SameArtifact(requested) && recorded.Distribution == requested.Distribution
}

// hostdTokenClient opens hostd's lifecycle socket with the installation capability from its root-owned token file.
func hostdTokenClient(socket, tokenFile string, timeout time.Duration, ownerSID string) (*hostdproto.Client, error) {
	info, err := os.Lstat(tokenFile)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() != 32 {
		return nil, ErrInvalidRequest
	}
	file, err := os.Open(tokenFile)
	if err != nil {
		return nil, err
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		file.Close()
		return nil, ErrInvalidRequest
	}
	token, readErr := io.ReadAll(io.LimitReader(file, 33))
	closeErr := file.Close()
	if readErr != nil || closeErr != nil {
		return nil, errors.Join(readErr, closeErr)
	}
	if len(token) != 32 {
		return nil, ErrInvalidRequest
	}
	return hostdproto.NewClient(socket, token, timeout, ownerSID)
}
