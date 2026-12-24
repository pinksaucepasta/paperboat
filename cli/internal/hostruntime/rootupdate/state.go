package rootupdate

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/pinksaucepasta/paperboat/shared/releasepolicy"
)

// Files under statedir.UpdateDir() (root/update, root or SYSTEM only). Every read goes through
// statedir.ReadRootFile (owner, mode, no symlink, size limit); nothing here is ever taken from the login user.
const (
	pendingName     = "pending.json"
	badName         = "bad.json"
	lastName        = "last.json"
	settingsName    = "settings.json"
	maintenanceName = "maintenance.json"
	deferralName    = "deferral.json"
	cohortName      = "cohort-id"
	tufName         = "tuf"
	suppliedName    = "supplied" // private copies of .pb-update files (stageBundle)
	maxStateBytes   = 64 << 10
	maxBadVersions  = 64
)

// Pending is written just before the installed binary is replaced, and read by ConfirmOrRollback on the next start.
type Pending struct {
	From   string    `json:"from"`
	To     string    `json:"to"`
	At     time.Time `json:"at"`
	SHA256 string    `json:"sha256,omitempty"` // the new binary's signed digest
	Source string    `json:"source,omitempty"` // sourceSupplied for `pb update --from`
	// PreviousSHA256 / PreviousLength identify pb.previous; the rollback restores only exactly those bytes.
	PreviousSHA256 string `json:"previous_sha256"`
	PreviousLength int64  `json:"previous_length"`
	Starts         int    `json:"starts,omitempty"` // starts of paperboatd seen while this update was pending
	// Deadline is when the confirming start rolls back at the latest (ready limit plus stability window from its
	// start), for pb doctor; zero until the new version's paperboatd starts confirming.
	Deadline time.Time `json:"deadline,omitzero"`
	// Baseline is the host's own report just before the swap (nil: not running): ConfirmOrRollback confirms only a
	// new version that is no worse (notWorse).
	Baseline *Health `json:"baseline,omitempty"`
}

// Bad lists versions that failed their health check here; the automatic updater never installs them again.
type Bad struct {
	Versions []string `json:"versions"`
}

// Outcome is the last update result, shown by pb status / pb doctor through OpUpdateState.
type Outcome struct {
	// Result: "updated", "rolled_back", "failed", "restarting", "waiting". Only answered, never recorded: "up_to_date",
	// "no_version" (the server names none), "newer" (pb is newer than To, the server's), "older" (To needs a yes first) and
	// "add_again" (To keeps its data in another format).
	Result string    `json:"result"`
	From   string    `json:"from,omitempty"`
	To     string    `json:"to,omitempty"`
	At     time.Time `json:"at"`
	Error  string    `json:"error,omitempty"`
	// Output is a rolled-back version's last output lines, redacted (candidateTail): why it failed.
	Output string `json:"output,omitempty"`
	// Source is "supplied" for a build installed with `pb update --from` (empty for a release); SHA256 is the new
	// binary's digest. The supplied file's path is never recorded: status is readable by every local account.
	Source string `json:"source,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	// ServerSilent: the server did not answer, To is its last named version.
	ServerSilent bool `json:"server_silent,omitempty"`
}

// Status is OpUpdateState's result.
type Status struct {
	Version   string   `json:"version"`
	Previous  string   `json:"previous,omitempty"` // version kept in pb.previous, if known
	Pending   *Pending `json:"pending,omitempty"`
	Last      *Outcome `json:"last,omitempty"`
	Bad       []string `json:"bad,omitempty"`
	Automatic bool     `json:"automatic"`
	Available string   `json:"available,omitempty"` // the version the server names, when newer and installable
	// ServerVersion is the version this computer's server last named. State is how this computer stands to it: "" (on it),
	// "waiting" (for the nightly window), "available" (automatic updates are off), "held" (Held is what it waits for), "needed"
	// (below the server's minimum), "updating", "newer" (than the server), "withdrawn" or "unknown" (the named version).
	ServerVersion string `json:"server_version,omitempty"`
	State         string `json:"state,omitempty"`
	Held          string `json:"held,omitempty"`
	// The automatic updater's last check, the next one and the last check failure (empty: none).
	LastCheck   time.Time `json:"last_check,omitzero"`
	NextCheck   time.Time `json:"next_check,omitzero"`
	LastFailure string    `json:"last_failure,omitempty"`
	// The configured local maintenance time (HH:MM) and, with automatic updates on, the next window (pb update settings).
	LocalTime       string    `json:"local_time,omitempty"`
	NextMaintenance time.Time `json:"next_maintenance_at,omitzero"`
	Supported       bool      `json:"supported"`        // false: user mode or a build with no release source
	Reason          string    `json:"reason,omitempty"` // why updates are not supported here
}

func updatePath(name string) string { return filepath.Join(statedir.UpdateDir(), name) }

// PreviousBinary is statedir.UpdateDir()/pb.previous (pb.previous.exe on Windows).
func PreviousBinary() string { return updatePath(previousName) }

func readJSON(name string, value any) (bool, error) {
	data, err := statedir.ReadRootFile(updatePath(name), maxStateBytes)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(data, value); err != nil {
		return false, fmt.Errorf("reading %s: %w", name, err)
	}
	return true, nil
}

func writeJSON(name string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return statedir.WriteRootFile(updatePath(name), data)
}

func removeState(name string) error {
	err := os.Remove(updatePath(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

var labelPattern = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// validLabel accepts a release version or a build label such as dev-ab12cd3 (the running or a supplied build's
// version). Only a release version has an order (validVersion); a label is a safe name and nothing more.
func validLabel(value string) bool { return labelPattern.MatchString(value) }

func readPending() (*Pending, error) {
	var pending Pending
	found, err := readJSON(pendingName, &pending)
	if err != nil || !found {
		return nil, err
	}
	if !validLabel(pending.To) || !validLabel(pending.From) || pending.PreviousLength <= 0 || !releasepolicy.IsDigest(strings.ToLower(pending.PreviousSHA256)) ||
		pending.Source != "" && pending.Source != sourceSupplied || pending.SHA256 != "" && !releasepolicy.IsDigest(strings.ToLower(pending.SHA256)) {
		return nil, fmt.Errorf("the pending update record is incomplete")
	}
	return &pending, nil
}

func readBad() (Bad, error) {
	var bad Bad
	_, err := readJSON(badName, &bad)
	return bad, err
}

func isBad(version string) (bool, error) {
	bad, err := readBad()
	if err != nil {
		return false, err
	}
	return slices.Contains(bad.Versions, version), nil
}

func markBad(version string) error {
	bad, err := readBad()
	if err != nil {
		// An unreadable list must not stop the rollback; start a new one that holds at least this version.
		bad = Bad{}
	}
	if slices.Contains(bad.Versions, version) {
		return nil
	}
	bad.Versions = append(bad.Versions, version)
	if len(bad.Versions) > maxBadVersions {
		bad.Versions = bad.Versions[len(bad.Versions)-maxBadVersions:]
	}
	return writeJSON(badName, bad)
}

// pruneBad drops bad marks for versions older than latest: a mark only ever blocks that exact version, and the
// login user (who can make the host child fail) must not be able to pin the machine to an old version.
func pruneBad(latest string) {
	bad, err := readBad()
	if err != nil || len(bad.Versions) == 0 {
		return
	}
	kept := bad.Versions[:0]
	for _, version := range bad.Versions {
		if compareVersion(version, latest) >= 0 {
			kept = append(kept, version)
		}
	}
	if len(kept) != len(bad.Versions) {
		_ = writeJSON(badName, Bad{Versions: kept})
	}
}

func readLast() (*Outcome, error) {
	var last Outcome
	found, err := readJSON(lastName, &last)
	if err != nil || !found {
		return nil, err
	}
	return &last, nil
}

func recordOutcome(outcome Outcome) error { return writeJSON(lastName, outcome) }
