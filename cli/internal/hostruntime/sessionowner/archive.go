package sessionowner

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workloadbridge"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// archiveTurn serializes this process's use of ended owners' stores, independently of live terminal operations: a store it
// has locked itself must not look like one whose owner runs.
var archiveTurn = make(chan struct{}, 1)

// NewArchiveReader runs inside the current account-user owner. Root hostd
// requests only a protected generation and never opens account-controlled DBs.
func NewArchiveReader(root string, active Descriptor) (func(context.Context, string, bool) (workloadbridge.ArchiveMetadata, error), error) {
	if !absolute(root) || active.Validate() != nil || !currentAccount(active) {
		return nil, ErrInvalid
	}
	declared, err := Read(filepath.Join(root, active.Generation+".json"))
	if err != nil || declared != active {
		return nil, errors.Join(ErrInvalid, err)
	}
	return func(ctx context.Context, generation string, held bool) (_ workloadbridge.ArchiveMetadata, resultErr error) {
		out := workloadbridge.ArchiveMetadata{Generation: generation}
		if ctx == nil || !ValidGeneration(generation) || generation == active.Generation {
			return out, ErrInvalid
		}
		select {
		case archiveTurn <- struct{}{}:
			defer func() { <-archiveTurn }()
		case <-ctx.Done():
			return out, ctx.Err()
		}
		d, err := Read(filepath.Join(root, generation+".json"))
		if err != nil {
			return out, err
		}
		if d.Generation != generation || !sameAccount(d, active) {
			return out, ErrInvalid
		}
		unlock, err := LockStore(d)
		if errors.Is(err, ErrBusy) {
			if held {
				out.HeldIDs = heldIDs(ctx, d.StoreRoot())
			}
			return out, nil
		}
		if err != nil {
			return out, err
		}
		defer func() { resultErr = errors.Join(resultErr, unlock()) }()
		durable, err := store.OpenReadOnly(ctx, d.StoreRoot())
		if errors.Is(err, fs.ErrNotExist) {
			// An owner that never started has no store and so no history.
			out.Available, out.Snapshots = true, []session.Snapshot{}
			return out, nil
		}
		if err != nil {
			return out, err
		}
		defer func() { resultErr = errors.Join(resultErr, durable.Close()) }()
		records, all, err := durable.BoundedSessionMetadata(ctx, session.MaxListedRecords, workloadbridge.MaxBodyBytes/2)
		if err != nil {
			return out, err
		}
		if snapshots, stopped := stoppedSnapshots(records); stopped {
			out.Available, out.Snapshots = true, snapshots
			out.LeftOut = !all || len(snapshots) < len(records)
		}
		return out, nil
	}, nil
}

// DeleteArchived deletes a terminal from the store of every owner of this account that has ended. An update removes such an
// owner from the catalog but leaves its store, so the stores are found on disk. A damaged database that was set aside can
// no longer be read, so it goes too, whatever terminals it had. An error means that a store may still have the terminal.
func DeleteArchived(ctx context.Context, active Descriptor, id string) (workloadbridge.ArchiveDeletion, error) {
	var out workloadbridge.ArchiveDeletion
	select {
	case archiveTurn <- struct{}{}:
		defer func() { <-archiveTurn }()
	case <-ctx.Done():
		return out, ctx.Err()
	}
	entries, err := os.ReadDir(filepath.Dir(active.PrivateRoot()))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return out, err
	}
	var failed error
	for _, entry := range entries {
		if !entry.IsDir() || !ValidGeneration(entry.Name()) {
			continue
		}
		d := active
		d.Generation, d.Endpoint, d.InitialStore = entry.Name(), SessionsEndpoint(entry.Name()), false
		failed = errors.Join(failed, store.RemoveSetAside(d.StoreRoot()))
		if d.Generation == active.Generation {
			continue // this process has it open
		}
		deleted, err := deleteFromStore(ctx, d, id)
		if errors.Is(err, ErrBusy) {
			out.Running = append(out.Running, d.Generation)
			continue
		}
		out.Deleted = out.Deleted || deleted
		failed = errors.Join(failed, err)
	}
	return out, failed
}

func deleteFromStore(ctx context.Context, d Descriptor, id string) (_ bool, resultErr error) {
	if _, err := os.Lstat(filepath.Join(d.StoreRoot(), "state.db")); errors.Is(err, fs.ErrNotExist) {
		return false, nil // nothing to lock either
	}
	unlock, err := LockStore(d)
	if err != nil {
		return false, err
	}
	defer func() { resultErr = errors.Join(resultErr, unlock()) }()
	return store.DeleteStoppedSession(ctx, d.StoreRoot(), id)
}

// heldIDs reads which sessions a live owner runs from its store, for a router that gets no answer from the owner itself.
// The store takes readers beside its writer. What cannot be read is logged and holds nothing.
func heldIDs(ctx context.Context, root string) []string {
	var records []store.Session
	durable, err := store.OpenReadOnly(ctx, root)
	if err == nil {
		records, _, err = durable.BoundedSessionMetadata(ctx, session.MaxListedRecords, workloadbridge.MaxBodyBytes/2)
		err = errors.Join(err, durable.Close())
	}
	if err != nil {
		diagnosticlog.TryWarn("the sessions of an owner that does not answer could not be read", "error", err.Error())
	}
	var ids []string
	for _, record := range records {
		if session.State(record.State).HoldsProcess() {
			ids = append(ids, record.ID)
		}
	}
	return ids
}

// stoppedSnapshots is an archived owner's history, or false while one of its sessions may still run. A record that
// describes no stopped session is left out: it must not keep the machine from opening terminals.
func stoppedSnapshots(records []store.Session) ([]session.Snapshot, bool) {
	snapshots := make([]session.Snapshot, 0, len(records))
	for _, record := range records {
		snapshot, err := session.StoppedSnapshot(record)
		if errors.Is(err, session.ErrUpdateBusy) {
			return nil, false
		}
		if err != nil {
			diagnosticlog.TryWarn("an archived terminal record was left out", "state", record.State, "error", err.Error())
			continue
		}
		snapshots = append(snapshots, snapshot)
	}
	return snapshots, true
}
