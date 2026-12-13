package hostruntimecmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/rootupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// keepAwakeRecord is the keep-awake policy paperboatd last applied (root/keep-awake.json), what the old host service
// kept in its state file: it is applied again at start, before the host child has resolved anything, and the
// pending/applied/error status survives a restart.
type keepAwakeRecord struct {
	On         bool      `json:"on"`
	Version    int64     `json:"version"`
	Status     string    `json:"status"` // pending | applied | error
	ErrorCode  string    `json:"error_code,omitempty"`
	ObservedAt time.Time `json:"observed_at"`
}

const keepAwakeApplyFailed = "availability_apply_failed"

func keepAwakeFile() string { return filepath.Join(statedir.RootDir(), "keep-awake.json") }

// KeepAwake is OpKeepAwake: the host child hands over the availability policy it resolved; paperboatd applies it and
// answers what it observed (status, rollbacks, update health, its own version), which the host child reports as is.
func (d *paperboatd) KeepAwake(ctx context.Context, args adminapi.KeepAwakeArgs) (adminapi.Observation, error) {
	if !d.platform.Root() {
		return adminapi.Observation{}, errUnavailableUserMode
	}
	return d.applyKeepAwake(ctx, args.On, args.Version)
}

// applyKeepAwake persists the wanted policy as pending, applies it and persists the outcome. An unchanged, already
// applied policy is only applied again (the applier skips what is in place) and rewritten only if that fails.
func (d *paperboatd) applyKeepAwake(ctx context.Context, on bool, version int64) (adminapi.Observation, error) {
	d.keepAwakeMu.Lock()
	defer d.keepAwakeMu.Unlock()
	previous := d.keepAwake
	changed := previous.On != on || previous.Version != version || previous.Status != "applied"
	record := keepAwakeRecord{On: on, Version: version, Status: "pending"}
	if changed {
		if err := writeKeepAwake(record); err != nil {
			return adminapi.Observation{}, err
		}
	}
	err := d.platform.KeepAwake(ctx, on)
	record.Status, record.ObservedAt = "applied", d.now().UTC()
	if err != nil {
		record.Status, record.ErrorCode = "error", keepAwakeApplyFailed
		fmt.Fprintln(d.stderr, "paperboatd: applying the keep-awake policy failed:", err)
	}
	if changed || record.Status != "applied" {
		if err := writeKeepAwake(record); err != nil {
			return adminapi.Observation{}, err
		}
	}
	d.keepAwake = record
	return d.keepAwakeObservation(ctx, record), nil
}

func writeKeepAwake(record keepAwakeRecord) error {
	data, err := json.Marshal(record)
	if err == nil {
		err = os.MkdirAll(statedir.RootDir(), 0o700)
	}
	if err == nil {
		err = writeRootFile(keepAwakeFile(), data)
	}
	if err != nil {
		return fmt.Errorf("saving the keep-awake policy failed: %w", err)
	}
	return nil
}

// restoreKeepAwake applies the policy kept from the previous run, so a machine told to stay awake does so from the
// start, also while the host child cannot reach the server yet. Nothing is applied for allow-sleep.
func (d *paperboatd) restoreKeepAwake(ctx context.Context) {
	if !d.platform.Root() {
		return
	}
	data, err := statedir.ReadRootFile(keepAwakeFile(), 4<<10)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var record keepAwakeRecord
	if err == nil {
		err = json.Unmarshal(data, &record)
	}
	if err == nil && record.Version < 0 {
		err = errors.New("negative policy version")
	}
	if err != nil {
		fmt.Fprintln(d.stderr, "paperboatd: ignoring the saved keep-awake policy:", err)
		return
	}
	if !record.On {
		d.keepAwakeMu.Lock()
		d.keepAwake = record
		d.keepAwakeMu.Unlock()
		return
	}
	if _, err := d.applyKeepAwake(ctx, true, record.Version); err != nil {
		fmt.Fprintln(d.stderr, "paperboatd: applying the saved keep-awake policy failed:", err)
	}
}

// keepAwakeObservation is the answer for the host child: the record, this paperboatd's version and the updater's
// rollbacks (one per version marked bad) and health.
func (d *paperboatd) keepAwakeObservation(ctx context.Context, record keepAwakeRecord) adminapi.Observation {
	rollbacks, health := uint64(0), "unknown"
	var state rootupdate.Status
	// rootupdate returns what it could read beside an error; an unreadable record only leaves the health unknown.
	if data, _ := d.UpdateState(ctx); json.Unmarshal(data, &state) == nil && state.Supported {
		rollbacks, health = uint64(len(state.Bad)), "healthy"
		if state.Pending != nil || state.Last != nil && state.Last.Result == "failed" {
			health = "recovery_required"
		}
	}
	return adminapi.Observation{On: record.On, Version: record.Version, Status: record.Status, ErrorCode: record.ErrorCode,
		ObservedAt: record.ObservedAt, HostServiceVersion: buildinfo.Version, UpdateRollbacks: rollbacks, UpdateHealth: health}
}
