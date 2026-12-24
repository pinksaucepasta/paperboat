package daemoncmd

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/appidentity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// covR2HostChildAFakeWork is a hostd workload owner with preset busy answers.
type covR2HostChildAFakeWork struct {
	sshStreams    int
	fileTransfers int
}

var _ hostruntimecmd.HostChildWork = (*covR2HostChildAFakeWork)(nil)

func (f *covR2HostChildAFakeWork) OpenSSHStreams(context.Context) (int, error) {
	return f.sshStreams, nil
}

func (f *covR2HostChildAFakeWork) HandleUpdateGate(context.Context, hostdproto.UpdateGateRequest) (hostdproto.UpdateGateResponse, error) {
	return hostdproto.UpdateGateResponse{}, nil
}

func (f *covR2HostChildAFakeWork) Whois(context.Context, string, netip.AddrPort) (appidentity.Visitor, error) {
	return appidentity.Visitor{}, nil
}

func (f *covR2HostChildAFakeWork) FileTransfers(context.Context) (int, error) {
	return f.fileTransfers, nil
}

// covR2HostChildASetWork puts the given owner in the host child's work slot for the test and restores the
// previous one after.
func covR2HostChildASetWork(t *testing.T, owner hostruntimecmd.HostChildWork) {
	t.Helper()
	hostChildWork.Lock()
	old := hostChildWork.owner
	hostChildWork.owner = owner
	hostChildWork.Unlock()
	t.Cleanup(func() {
		hostChildWork.Lock()
		hostChildWork.owner = old
		hostChildWork.Unlock()
	})
}

// While hostd has not set its workload owner (or has gone away), the work socket's busy answers must refuse
// with os.ErrNotExist instead of reporting zero or panicking; with an owner set, that exact owner is handed
// back, so its counts are the ones reported.
func TestCovR2HostChildACurrentHostChildWorkRefusesWithoutOwnerAndReturnsOwner(t *testing.T) {
	covR2HostChildASetWork(t, nil)
	owner, err := currentHostChildWork()
	if !errors.Is(err, os.ErrNotExist) || owner != nil {
		t.Fatalf("without an owner: owner=%v err=%v, want nil, os.ErrNotExist", owner, err)
	}

	fake := &covR2HostChildAFakeWork{sshStreams: 7, fileTransfers: 4}
	covR2HostChildASetWork(t, fake)
	owner, err = currentHostChildWork()
	if err != nil {
		t.Fatalf("with an owner: %v", err)
	}
	if owner != hostruntimecmd.HostChildWork(fake) {
		t.Fatalf("owner = %v, want the fake owner", owner)
	}
	if got, err := owner.OpenSSHStreams(context.Background()); err != nil || got != 7 {
		t.Fatalf("open SSH streams = %d, %v, want 7 from the owner", got, err)
	}
	if got, err := owner.FileTransfers(context.Background()); err != nil || got != 4 {
		t.Fatalf("file transfers = %d, %v, want 4 from the owner", got, err)
	}

	covR2HostChildASetWork(t, nil)
	owner, err = currentHostChildWork()
	if !errors.Is(err, os.ErrNotExist) || owner != nil {
		t.Fatalf("after the owner went away: owner=%v err=%v, want nil, os.ErrNotExist", owner, err)
	}
}

// prepare creates the host child's four state directories owner-only, and creating them again keeps what is
// already there.
func TestCovR2HostChildAHostChildLayoutPrepareCreatesOwnerOnlyDirs(t *testing.T) {
	base := t.TempDir()
	layout := hostChildLayout{
		runtime:  filepath.Join(base, "runtime"),
		hostdDir: filepath.Join(base, "runtime", "hostd"),
		work: localapi.Paths{
			StateRoot:   filepath.Join(base, "runtime", "daemon"),
			RuntimeRoot: filepath.Join(base, "run", "user"),
			SocketPath:  filepath.Join(base, "run", "user", "pb.sock"),
			LockPath:    filepath.Join(base, "runtime", "daemon", "daemon.lock"),
		},
	}
	dirs := []string{layout.runtime, layout.hostdDir, layout.work.StateRoot, layout.work.RuntimeRoot}
	if err := layout.prepare(); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	sentinel := filepath.Join(layout.runtime, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := layout.prepare(); err != nil {
		t.Fatalf("second prepare: %v", err)
	}
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "keep me" {
		t.Fatalf("sentinel after re-prepare: %q, %v", data, err)
	}
	for _, dir := range dirs {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("dir %s: %v", dir, err)
		}
		if !info.IsDir() {
			t.Fatalf("%s is not a directory", dir)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
			t.Fatalf("%s mode = %o, want 0700", dir, info.Mode().Perm())
		}
	}
}

// A path blocked by a regular file fails prepare with the directory named, after the earlier directories were
// created; later directories are not created and the blocking file is left alone.
func TestCovR2HostChildAHostChildLayoutPrepareNamesTheDirItCannotCreate(t *testing.T) {
	base := t.TempDir()
	layout := hostChildLayout{
		runtime:  filepath.Join(base, "runtime"),
		hostdDir: filepath.Join(base, "runtime", "hostd"),
		work: localapi.Paths{
			StateRoot:   filepath.Join(base, "runtime", "daemon"),
			RuntimeRoot: filepath.Join(base, "run", "user"),
		},
	}
	if err := os.MkdirAll(layout.runtime, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layout.work.StateRoot, []byte("not a dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := layout.prepare()
	if err == nil {
		t.Fatal("prepare succeeded with a file where the state root directory belongs")
	}
	if want := "creating " + layout.work.StateRoot + " failed"; !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want it to name %q", err, want)
	}
	for _, dir := range []string{layout.runtime, layout.hostdDir} {
		if info, statErr := os.Stat(dir); statErr != nil || !info.IsDir() {
			t.Fatalf("%s should have been created before the failure: %v", dir, statErr)
		}
	}
	if _, statErr := os.Stat(layout.work.RuntimeRoot); !os.IsNotExist(statErr) {
		t.Fatalf("runtime root after the failure: stat err = %v, want not-exist (prepare stops at the failure)", statErr)
	}
	if data, readErr := os.ReadFile(layout.work.StateRoot); readErr != nil || string(data) != "not a dir" {
		t.Fatalf("the blocking file after the failure: %q, %v", data, readErr)
	}
}

// The layout is the runtime state root with hostd under it, and the work socket paths localapi resolves for
// this user: on unix the socket under the run directory, on Windows the per-user work pipe.
func TestCovR2HostChildACurrentHostChildLayout(t *testing.T) {
	root := t.TempDir()
	if runtime.GOOS != "windows" {
		// The unix work socket path is capped at 100 chars (localapi), and a t.TempDir path on darwin can
		// exceed it; a short /tmp root keeps the socket in bounds (the localapi tests' localAPITestDir).
		dir, err := os.MkdirTemp("/tmp", "pb-hc-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		root = dir
	}
	base := filepath.Join(root, "base")
	run := filepath.Join(root, "run")
	t.Cleanup(statedir.SetBaseForTest(base, run))
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", "")

	layout, err := currentHostChildLayout()
	if err != nil {
		t.Fatalf("currentHostChildLayout: %v", err)
	}
	wantRuntime := filepath.Join(base, "user", "runtime")
	if layout.runtime != wantRuntime {
		t.Fatalf("runtime = %q, want %q", layout.runtime, wantRuntime)
	}
	if layout.hostdDir != filepath.Join(wantRuntime, "hostd") {
		t.Fatalf("hostdDir = %q, want %q", layout.hostdDir, filepath.Join(wantRuntime, "hostd"))
	}
	if runtime.GOOS == "windows" {
		sid, err := hostdOwnerSID()
		if err != nil {
			t.Fatal(err)
		}
		prefix := `\\.\pipe\paperboat-hostd-` + sid + "-"
		if !strings.HasPrefix(layout.hostdSocket, prefix) || len(layout.hostdSocket) != len(prefix)+32 {
			t.Fatalf("hostdSocket = %q, want %s<32 random hex>", layout.hostdSocket, prefix)
		}
		if !strings.HasPrefix(layout.work.SocketPath, statedir.WorkPipe(sid)) {
			t.Fatalf("work socket = %q, want the %q work pipe", layout.work.SocketPath, statedir.WorkPipe(sid))
		}
		if layout.work.RuntimeRoot != filepath.Join(layout.work.StateRoot, "run") {
			t.Fatalf("work runtime root = %q, want %q", layout.work.RuntimeRoot, filepath.Join(layout.work.StateRoot, "run"))
		}
	} else {
		if layout.hostdSocket != filepath.Join(layout.hostdDir, "hostd.sock") {
			t.Fatalf("hostdSocket = %q, want %q", layout.hostdSocket, filepath.Join(layout.hostdDir, "hostd.sock"))
		}
		if layout.work.StateRoot != filepath.Join(wantRuntime, "daemon") {
			t.Fatalf("work state root = %q, want %q", layout.work.StateRoot, filepath.Join(wantRuntime, "daemon"))
		}
		if layout.work.RuntimeRoot != filepath.Join(run, "user") {
			t.Fatalf("work runtime root = %q, want %q", layout.work.RuntimeRoot, filepath.Join(run, "user"))
		}
		if layout.work.SocketPath != filepath.Join(run, "user", "pb.sock") {
			t.Fatalf("work socket = %q, want %q", layout.work.SocketPath, filepath.Join(run, "user", "pb.sock"))
		}
	}
	if layout.work.LockPath != filepath.Join(layout.work.StateRoot, "daemon.lock") {
		t.Fatalf("work lock = %q, want %q", layout.work.LockPath, filepath.Join(layout.work.StateRoot, "daemon.lock"))
	}
}
