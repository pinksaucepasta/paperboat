//go:build windows

package machineguard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func covR3win15CurrentSID(t *testing.T) *windows.SID {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil {
		t.Fatalf("current process token user: user=%v err=%v", user, err)
	}
	return user.User.Sid
}

// requirePrivilege must pass only for LocalSystem and refuse every other
// token (including an elevated administrator) with the exact message.
func TestCovR3Win15RequirePrivilegeMatchesCurrentSID(t *testing.T) {
	own := covR3win15CurrentSID(t)
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil || system == nil {
		t.Fatalf("create LocalSystem SID: sid=%v err=%v", system, err)
	}
	err = requirePrivilege()
	if own.Equals(system) {
		if err != nil {
			t.Fatalf("LocalSystem requirePrivilege = %v, want nil", err)
		}
		return
	}
	if err == nil || err.Error() != "machine guard must run as LocalSystem" {
		t.Fatalf("non-LocalSystem %s requirePrivilege = %v, want exact LocalSystem refusal",
			own.String(), err)
	}
}

// lockState must exclude a second handle, report that as errGuardRunning,
// and create the lock file; Close must release the lock and close the file
// so the path can be locked again.
func TestCovR3Win15LockStateExcludesAndReleases(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lock")

	firstCloser, err := lockState(path)
	if err != nil {
		t.Fatal(err)
	}
	if firstCloser == nil {
		t.Fatal("first lockState returned a nil closer")
	}
	first, ok := firstCloser.(*stateLock)
	if !ok || first == nil || first.file == nil {
		_ = firstCloser.Close()
		t.Fatalf("first lockState closer = %T, want *stateLock with a file", firstCloser)
	}
	firstClosed := false
	defer func() {
		if !firstClosed {
			_ = first.Close()
		}
	}()

	if info, err := os.Stat(path); err != nil || info.IsDir() || !info.Mode().IsRegular() {
		t.Fatalf("lock file after first lockState: info=%v err=%v, want a regular file", info, err)
	}

	second, err := lockState(path)
	if !errors.Is(err, errGuardRunning) {
		if second != nil {
			_ = second.Close()
		}
		t.Fatalf("second lockState err = %v, want errGuardRunning", err)
	}
	if second != nil {
		_ = second.Close()
		t.Fatal("second lockState returned a closer while the first holds the lock")
	}

	err = first.Close()
	firstClosed = true
	if err != nil {
		t.Fatalf("first lock Close: %v", err)
	}
	if _, err := first.file.Stat(); err == nil {
		t.Fatal("first lock file still usable after Close, want a closed file")
	}

	thirdCloser, err := lockState(path)
	if err != nil || thirdCloser == nil {
		t.Fatalf("lockState after Close: closer=%v err=%v, want a reacquired lock", thirdCloser, err)
	}
	third, ok := thirdCloser.(*stateLock)
	if !ok || third == nil || third.file == nil {
		_ = thirdCloser.Close()
		t.Fatalf("reacquired lockState closer = %T, want *stateLock with a file", thirdCloser)
	}
	thirdClosed := false
	defer func() {
		if !thirdClosed {
			_ = third.Close()
		}
	}()

	conflict, err := lockState(path)
	if !errors.Is(err, errGuardRunning) {
		if conflict != nil {
			_ = conflict.Close()
		}
		t.Fatalf("lockState while reacquired lock held err = %v, want errGuardRunning", err)
	}
	if conflict != nil {
		_ = conflict.Close()
		t.Fatal("lockState while reacquired lock held returned a closer")
	}

	err = third.Close()
	thirdClosed = true
	if err != nil {
		t.Fatalf("reacquired lock Close: %v", err)
	}
	if _, err := third.file.Stat(); err == nil {
		t.Fatal("reacquired lock file still usable after Close, want a closed file")
	}

	fourth, err := lockState(path)
	if err != nil || fourth == nil {
		t.Fatalf("third lockState after second Close: closer=%v err=%v, want a fresh lock", fourth, err)
	}
	if err := fourth.Close(); err != nil {
		t.Fatalf("third lock Close: %v", err)
	}

	missingDir := filepath.Join(dir, "missing")
	missing, err := lockState(filepath.Join(missingDir, "lock"))
	if err == nil {
		if missing != nil {
			_ = missing.Close()
		}
		t.Fatal("lockState in a missing directory succeeded, want an error")
	}
	if missing != nil {
		_ = missing.Close()
		t.Fatal("lockState in a missing directory returned a closer")
	}
	if errors.Is(err, errGuardRunning) {
		t.Fatalf("lockState in a missing directory err = %v, want an open error, not errGuardRunning", err)
	}
	if _, statErr := os.Stat(missingDir); !os.IsNotExist(statErr) {
		t.Fatalf("missing directory after failed lockState: stat err = %v, want it still missing", statErr)
	}
}

// applyProtection must honour a cancelled context before touching WFP:
// the error is the context error and no policy is applied.
func TestCovR3Win15ApplyProtectionCancelledContext(t *testing.T) {
	sid := covR3win15CurrentSID(t).String()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	leases := []*guardedLease{{
		hostname: "covr3win15.example.test",
		ip:       "127.100.0.15",
		uid:      sid,
	}}
	err := applyProtection(ctx, Config{LoopbackCIDR: "127.100.0.0/16"}, leases)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("applyProtection with cancelled ctx = %v, want context.Canceled without applying WFP policy", err)
	}
}

// lockState must not follow a link at the lock path (O_NOFOLLOW on Unix): a link would let the lock and its
// creation land on another file.
func TestCovR3Win15LockStateRefusesLinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "lock")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create a symlink on this runner: %v", err)
	}
	if closer, err := lockState(link); err == nil {
		closer.Close()
		t.Fatal("lockState followed a symlink at the lock path")
	}
	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink(filepath.Join(dir, "absent"), dangling); err != nil {
		t.Fatal(err)
	}
	if closer, err := lockState(dangling); err == nil {
		closer.Close()
		t.Fatal("lockState followed a dangling symlink")
	}
	if _, err := os.Lstat(filepath.Join(dir, "absent")); !os.IsNotExist(err) {
		t.Fatalf("lockState created the link target (err=%v)", err)
	}
}
