//go:build linux || darwin

package hostinstall

// stub_l9_p5_legacy_unix.go: the old multi-unit API that P5 deleted on Linux and macOS, kept only as types and
// failing functions so the callers in other parts' areas still compile until those parts delete them:
//   - carrier (CarrierConfig, ReadCarrier*, LockCarrier, CarrierOpenSSH, ...): TODO(l9-p3) one carrier in __host
//   - updater (PreparedUpdate*, RecoverInterrupted, PendingInstalledSource, LoadEnrolledOwner, HealMachineGuard,
//     ReconcileInstalledCarrier, InstalledSessionOwner*, MaintenanceBusyTimeoutError): TODO(l9-p7) rootupdate
//   - foreground supervisor (Request, ForegroundSessionOwner, PruneForegroundSessionOwnerPins): TODO(l9-p2)
// Every function returns errLegacyRemoved. The integrator deletes this file once those callers are gone.

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/selfupdate"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

var errLegacyRemoved = errors.New("removed by the one-service design (l9): this multi-unit path no longer exists")

const SchemaV1 = "paperboat.host-install/v1"

type Request struct {
	UpdateBundle           string                   `json:"update_bundle,omitempty"`
	Force                  bool                     `json:"force,omitempty"`
	SuppliedUpdate         bool                     `json:"supplied_update,omitempty"`
	Schema                 string                   `json:"schema"`
	Platform               string                   `json:"platform"`
	User                   string                   `json:"user"`
	UID                    int                      `json:"uid"`
	Group                  string                   `json:"group"`
	GID                    int                      `json:"gid"`
	Executable             string                   `json:"executable"`
	Artifact               bootstrap.ArtifactTarget `json:"artifact"`
	Source                 installsource.Source     `json:"source"`
	SessionOwnerGeneration string                   `json:"session_owner_generation,omitempty"`
	Home                   string                   `json:"home"`
	Path                   string                   `json:"path"`
	StateRoot              string                   `json:"state_root"`
	WorkspaceRoot          string                   `json:"workspace_root"`
	ControlURL             string                   `json:"control_url"`
	UserMachineID          string                   `json:"machine_id"`
	Shell                  string                   `json:"shell"`
	HelperListenAddress    string                   `json:"helper_listen_address"`
	EnrollmentPending      bool                     `json:"enrollment_pending"`
	InstallationGeneration int64                    `json:"installation_generation"`
}

type CarrierConfig struct {
	Schema   string               `json:"schema"`
	Instance string               `json:"instance"`
	Source   installsource.Source `json:"source"`
	// Generation names this carrier's own native unit or service, lock and control
	// socket (the source SHA-256 prefix, like session owners).
	Generation             string            `json:"generation,omitempty"`
	Executable             string            `json:"executable"`
	UID                    int               `json:"uid"`
	GID                    int               `json:"gid"`
	OwnerSID               string            `json:"owner_sid,omitempty"`
	User                   string            `json:"user"`
	Group                  string            `json:"group"`
	RuntimeRoot            string            `json:"runtime_root"`
	Environment            map[string]string `json:"environment"`
	WorkerAddress          string            `json:"worker_address"`
	HostdEndpoint          string            `json:"hostd_endpoint"`
	ControlEndpoint        string            `json:"control_endpoint"`
	HostdTokenFile         string            `json:"hostd_token_file"`
	DispatchCapabilityFile string            `json:"dispatch_capability_file"`
	LockPath               string            `json:"lock_path"`
}

type Recovery struct {
	// FinishSelf, when set, is left for the caller's own component once everything else is undone
	// (service.LifecycleManager.RecoverWithin): the caller runs it as its very last step, then exits.
	FinishSelf func(context.Context) error
	// Undone: an interrupted installation was found and its files and services restored.
	Undone bool
	// InstallRunning: the journal belongs to an installer that is still running; nothing was recovered.
	InstallRunning bool
	// Cleanup is what could not be withdrawn of the killed attempt's candidate (withdrawInterruptedCandidate). The
	// recovery itself completed: a leftover is reported, never a reason to leave the services unrestored.
	Cleanup error
}

type PreparedUpdateHooks struct {
	// Stage runs after verified binary promotion, before workload admission pauses.
	Stage        func(context.Context) error
	DrainTimeout time.Duration
	Prepare      func(context.Context) error
	Validate     func(context.Context) error
	// AuthorizeRestore is used by the Windows native owner only; Linux and macOS restore the running baseline ungated.
	AuthorizeRestore func(context.Context, installsource.Source, string) error
	// Bind builds Stage and Validate from the request the installation really runs with. A supplied
	// offline bundle has no source until the privileged helper has verified it, so the caller cannot know
	// the target version when it builds the hooks.
	Bind func(Request) (stage, validate func(context.Context) error)
}

// MaintenanceBusyTimeoutError means running work did not finish within the wait before an update.
type MaintenanceBusyTimeoutError struct{ Cause error }

func (e *MaintenanceBusyTimeoutError) Error() string { return hostdproto.ErrMaintenanceBusy.Error() }
func (e *MaintenanceBusyTimeoutError) Unwrap() error { return e.Cause }

var ErrRecoveryBusy = errors.New("another Paperboat process is undoing the interrupted installation; retry shortly")

func (c CarrierConfig) Validate() error { return errLegacyRemoved }
func ReadCarrierConfig(context.Context) (CarrierConfig, error) {
	return CarrierConfig{}, errLegacyRemoved
}
func ReadCarrierGeneration(context.Context, string) (CarrierConfig, error) {
	return CarrierConfig{}, errLegacyRemoved
}
func ActiveCarrierGeneration(context.Context) (string, error) { return "", errLegacyRemoved }
func CarrierOpenSSH(context.Context) (int, error)             { return 0, errLegacyRemoved }
func ReadCarrierCapability(context.Context, CarrierConfig) ([]byte, error) {
	return nil, errLegacyRemoved
}
func CarrierConfigPath() string                    { return "" }
func LockCarrier(CarrierConfig) (io.Closer, error) { return nil, errLegacyRemoved }
func ReconcileInstalledCarrier(context.Context, ...func(context.Context, string) ([]string, error)) error {
	return errLegacyRemoved
}
func HealMachineGuard(context.Context, installsource.Source, string) (bool, error) {
	return false, errLegacyRemoved
}
func RecoverInterrupted(context.Context, int, string) (Recovery, error) { return Recovery{}, nil }
func LoadEnrolledOwner(int) (Request, error)                            { return Request{}, errLegacyRemoved }
func PendingInstalledSource(int, string) (installsource.Source, bool, error) {
	return installsource.Source{}, false, nil
}
func PreparedUpdateRecoveryStarted(context.Context, int, installsource.Source, installsource.Source) (bool, error) {
	return false, nil
}
func ActivatePreparedUpdate(context.Context, int, string, installsource.Source, bool, PreparedUpdateHooks) error {
	return errLegacyRemoved
}
func RecoverPreparedUpdate(context.Context, int) (installsource.Source, error) {
	return installsource.Source{}, errLegacyRemoved
}
func FinalizePreparedUpdate(context.Context, int) error { return errLegacyRemoved }
func InstalledSessionOwnerCoordinator(context.Context, int) (sessionowner.Coordinator, error) {
	return sessionowner.Coordinator{}, errLegacyRemoved
}
func InstalledSessionOwnerRecorded(context.Context, int, installsource.Source) (bool, error) {
	return false, errLegacyRemoved
}
func ForegroundSessionOwner(context.Context, Request, string) (sessionowner.Catalog, sessionowner.Descriptor, error) {
	return sessionowner.Catalog{}, sessionowner.Descriptor{}, errLegacyRemoved
}
func PruneForegroundSessionOwnerPins(context.Context, sessionowner.Catalog, Request, string) error {
	return errLegacyRemoved
}

var (
	_ = bootstrap.ArtifactTarget{}
	_ = time.Second
)

// RuntimeStateDir was the old runtime state root. TODO(l9-p2): host_service_unix.go goes with __runtime-host-service.
func RuntimeStateDir(int) string { return statedir.RuntimeDir() }

// MachineGuardBrowserDomain went with the machine guard units. TODO(l9-p8): machineguard.RunInProcess learns the
// domain itself.
func MachineGuardBrowserDomain(context.Context, string) (string, error) { return "", errLegacyRemoved }

// Operator marker and hostd token paths, sudo directory switch. TODO(l9-p1): the operator gate and its callers in
// cmd/pb go (operator_gate_unix.go, sudo_directories_unix.go, uninstall_operator_unix.go).
func HostdTokenPath() string            { return "" }
func OperatorMarkerPath() string        { return "" }
func RecordedOperatorUID() (int, error) { return -1, errLegacyRemoved }
func UseOwnDirectoriesUnderSudo()       {}

// MachineGuardNotOlder: TODO(l9-p8) moves with the in-process machine guard.
func MachineGuardNotOlder(status machineguard.RuntimeStatus, version string, revision int) bool {
	if status.Version == version {
		return true
	}
	if order, err := selfupdate.CompareVersions(status.Version, version); err == nil {
		return order >= 0
	}
	if revision == 0 {
		return false
	}
	if _, err := selfupdate.CompareVersions(version, version); err == nil {
		return status.Revision > revision
	}
	return status.Revision >= revision
}
