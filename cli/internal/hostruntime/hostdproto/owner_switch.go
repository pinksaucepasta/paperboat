package hostdproto

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

// Owner presence operations (`pb service stop` / `pb service start`), the tailscale-down model: the owner's
// request parks hostd, which then serves nothing remote (no presence, no worker, no exec/terminal/ssh) and
// keeps that state across reboots until the owner starts it again. They ride the lifecycle socket, so the
// same peer check (enrolled UID or root on Unix; enrolled SID or SYSTEM pipe DACL on Windows) and the
// per-installation token gate them: another local user can neither stop nor start the machine.
const (
	OwnerStop  = "owner_stop"
	OwnerStart = "owner_start"
	OwnerState = "owner_state"
	// OwnerStoppedFile sits in hostd's own state directory next to fence.json.
	OwnerStoppedFile = "owner-stopped"
)

func isOwnerOperation(operation string) bool {
	return operation == OwnerStop || operation == OwnerStart || operation == OwnerState
}

// OwnerSwitch is hostd's persisted owner-stopped flag. Changed runs after the answer is written when a
// request flipped the flag; hostd then exits nonzero so its service manager restarts it in the new mode.
type OwnerSwitch struct {
	Path    string
	Changed func()
	// Parked is set by the parked hostd. The answer reports the mode of the hostd that answers, not the flag:
	// a serving hostd that just accepted owner_stop still answers "serving" until it exits, and a parked one that
	// accepted owner_start "stopped", so a client waiting on stop/start sees the restarted hostd's mode only.
	Parked bool
}

// OwnerStoppedAt reports whether the flag at path is set.
func OwnerStoppedAt(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func (o *OwnerSwitch) set(stopped bool) (bool, error) {
	if OwnerStoppedAt(o.Path) == stopped {
		return false, nil
	}
	if !stopped {
		if err := os.Remove(o.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		return true, nil
	}
	if err := os.MkdirAll(filepath.Dir(o.Path), 0o700); err != nil {
		return false, err
	}
	if err := os.WriteFile(o.Path, []byte("stopped by owner\n"), 0o600); err != nil {
		return false, err
	}
	return true, nil
}

// answerOwner handles one owner operation; after (possibly nil) runs once the answer was written.
func answerOwner(r WorkerControlRequest, owner *OwnerSwitch) (Message, func(), error) {
	if owner == nil || owner.Path == "" {
		return nil, nil, ErrNotReady
	}
	var after func()
	if r.Operation != OwnerState {
		changed, err := owner.set(r.Operation == OwnerStop)
		if err != nil {
			return nil, nil, err
		}
		if changed {
			after = owner.Changed
		}
	}
	stopped := owner.Parked
	return &WorkerControlResponse{Completed: true, OwnerStopped: &stopped}, after, nil
}

// ControlOwner sends one owner operation and returns whether the answering hostd is parked (stopped by its owner).
func ControlOwner(ctx context.Context, client WorkerControlClient, operation string) (bool, error) {
	if !isOwnerOperation(operation) {
		return false, ErrInvalidFrame
	}
	response, err := ControlWorker(ctx, client, WorkerControlRequest{Operation: operation})
	if err != nil {
		return false, err
	}
	if response.OwnerStopped == nil {
		return false, ErrInvalidFrame
	}
	return *response.OwnerStopped, nil
}

// GoodbyeFile is hostd's marker for "this machine is going away" (a stop signal: OS shutdown, uninstall, a
// service stop), next to OwnerStoppedFile. The worker's final observation is then the offline goodbye.
const GoodbyeFile = "goodbye"

// WriteGoodbye sets the marker; ClearGoodbye removes a stale one at start.
func WriteGoodbye(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, nil, 0o600)
}

func ClearGoodbye(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
