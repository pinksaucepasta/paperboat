package rootupdate

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/pinksaucepasta/paperboat/shared/releasepolicy"
)

// The signed-metadata (TUF) discovery below moved here unchanged in substance from workerupdate.TUFSource: it
// trusts only the embedded TUF root and the fixed stable release-index target (bootstrap.FetchVerifiedReleaseIndex,
// bootstrap.FetchVerifiedReleaseComponent); no current.json, redirect, caller-selected target path, or unsigned
// server field participates in update selection.

var (
	ErrInvalidRelease = errors.New("the signed release is invalid for this computer")
	ErrReleaseRevoked = errors.New("the release is revoked")
	// ErrDeferralUnavailable means a local deferral is malformed or cannot be read; selection fails closed.
	ErrDeferralUnavailable = errors.New("release deferral is unavailable")
)

// maxBinaryBytes bounds a release download (the signed length is checked against it before any byte is read).
const maxBinaryBytes int64 = 512 << 20

// standaloneFailureDomain is the only failure domain the host runtime has ever reported for cohort selection
// (runtime standaloneUpdateGate.target and the parked-hostd answer); paperboatd uses it directly.
const standaloneFailureDomain = "standalone"

// Release is the identity of the pb target in a verified release index. It is never populated from a local path or
// a caller.
type Release struct {
	Version            string `json:"version"`
	SHA256             string `json:"sha256"`
	Length             int64  `json:"length"`
	Platform           string `json:"platform"`
	Architecture       string `json:"architecture"`
	AuthenticodeSigned bool   `json:"authenticode_signed,omitempty"`
	ManifestSHA256     string `json:"manifest_sha256"`
}

// DeferralSource reads the single local deferral record (releaseeligibility.FileStore in production).
type DeferralSource interface {
	CurrentDeferral(context.Context) (releasepolicy.Deferral, bool, error)
}

// TUFSource resolves and fetches the signed pb release.
type TUFSource struct {
	RepositoryURL string
	StateRoot     string
	MachineID     string
	HTTP          *http.Client
	Now           func() time.Time
	Deferral      DeferralSource
}

// Resolve returns the newest signed, cohort-eligible release. found=false: nothing eligible.
func (s TUFSource) Resolve(ctx context.Context) (Release, bool, error) { return s.resolve(ctx, false) }

// ResolveManual bypasses only the signed cohort delay. It still verifies TUF, revocations, compatibility metadata,
// and every artifact hash.
func (s TUFSource) ResolveManual(ctx context.Context) (Release, bool, error) {
	return s.resolve(ctx, true)
}

func (s TUFSource) resolve(ctx context.Context, bypassCohort bool) (Release, bool, error) {
	now := s.now()
	index, err := bootstrap.FetchVerifiedReleaseIndex(ctx, s.RepositoryURL, filepath.Join(s.StateRoot, "index"), s.HTTP, now)
	if err != nil {
		return Release{}, false, err
	}
	eligible, err := s.eligible(ctx, index, now, bypassCohort)
	if err != nil || !eligible {
		return Release{}, false, err
	}
	release, ok := releaseFromIndex(index)
	if !ok {
		return Release{}, false, ErrInvalidRelease
	}
	return release, true, nil
}

func (s TUFSource) eligible(ctx context.Context, index releaseindex.Index, now time.Time, bypassCohort bool) (bool, error) {
	if index.Validate(now) != nil || !releasepolicy.IsIdentifier(s.MachineID) {
		return false, ErrInvalidRelease
	}
	if !offered(index, now) {
		return false, nil
	}
	if s.Deferral == nil {
		return false, ErrDeferralUnavailable
	}
	deferral, present, err := s.Deferral.CurrentDeferral(ctx)
	if err != nil {
		return false, errors.Join(ErrDeferralUnavailable, err)
	}
	// A deferral covers only the release it was granted for (F14-09); a malformed grant, or another plan of this
	// same version, still fails closed.
	if present && deferral.Version != index.Version && deferral.Validate() == nil {
		present = false
	}
	if present {
		active, err := index.DeploymentPlan.DeferralActive(deferral, now)
		if err != nil {
			return false, errors.Join(ErrDeferralUnavailable, err)
		}
		if active {
			return false, nil
		}
	}
	return index.EligibleFor(releaseindex.EligibilityInput{MachineID: s.MachineID, Platform: index.Platform, Architecture: index.Architecture, FailureDomain: standaloneFailureDomain, Now: now, BypassCohort: bypassCohort}), nil
}

// offered: the signed index offers its release for install now: not revoked, not below its own minimum version, its
// rollout active (not paused or quarantined) and its creation time reached. Updates and offline bundles share it.
func offered(index releaseindex.Index, now time.Time) bool {
	return !index.Revoked && (index.MinimumVersion == "" || compareVersion(index.Version, index.MinimumVersion) >= 0) &&
		index.DeploymentPlan != nil && index.DeploymentPlan.RolloutState == releasepolicy.RolloutStateActive && !now.Before(index.CreatedAt)
}

// Fetch returns the verified pb target for release, re-checking that the signed index still names exactly it.
// The stream is still untrusted until stage() has hash-, length-, format- and signature-checked the copy.
func (s TUFSource) Fetch(ctx context.Context, release Release) (io.ReadCloser, error) {
	now := s.now()
	index, err := bootstrap.FetchVerifiedReleaseIndex(ctx, s.RepositoryURL, filepath.Join(s.StateRoot, "index"), s.HTTP, now)
	if err != nil {
		return nil, err
	}
	selected, ok := releaseFromIndex(index)
	if !ok || !activeVersionPermitted(index, release.Version) || selected != release {
		return nil, ErrInvalidRelease
	}
	path, err := bootstrap.FetchVerifiedReleaseComponent(ctx, s.RepositoryURL, filepath.Join(s.StateRoot, "targets"), index, "pb", s.HTTP, now)
	if err != nil {
		return nil, err
	}
	return os.Open(path)
}

func (s TUFSource) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func releaseFromIndex(index releaseindex.Index) (Release, bool) {
	target, ok := index.Component("pb")
	if !ok {
		return Release{}, false
	}
	return Release{Version: index.Version, SHA256: target.SHA256, Length: target.Length, Platform: target.Platform, Architecture: target.Architecture, AuthenticodeSigned: target.AuthenticodeSigned, ManifestSHA256: index.ManifestSHA256}, true
}

func activeVersionPermitted(index releaseindex.Index, version string) bool {
	if !validVersion(version) || index.Version == version && index.Revoked || index.MinimumVersion != "" && compareVersion(version, index.MinimumVersion) < 0 {
		return false
	}
	for _, revoked := range index.RevokedVersions {
		if revoked == version {
			return false
		}
	}
	return true
}

func validVersion(value string) bool {
	parts := strings.Split(value, ".")
	if len(parts) != 4 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		if _, err := strconv.ParseUint(part, 10, 32); err != nil {
			return false
		}
	}
	return true
}

// compareVersion orders two valid versions; an invalid one sorts lowest (a dev build updates to any release).
func compareVersion(left, right string) int {
	if !validVersion(left) || !validVersion(right) {
		switch {
		case validVersion(left):
			return 1
		case validVersion(right):
			return -1
		}
		return 0
	}
	l, r := strings.Split(left, "."), strings.Split(right, ".")
	for i := range 4 {
		lv, _ := strconv.ParseUint(l[i], 10, 32)
		rv, _ := strconv.ParseUint(r[i], 10, 32)
		if lv < rv {
			return -1
		}
		if lv > rv {
			return 1
		}
	}
	return 0
}
