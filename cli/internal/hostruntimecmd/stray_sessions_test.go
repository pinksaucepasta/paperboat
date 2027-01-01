//go:build linux || darwin || windows

package hostruntimecmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

const strayRole = "PB_TEST_STRAY_SESSIONS"

// A copy of this test binary stands in for the installed pb: with daemon __sessions it stays alive (on Windows
// start_sessions_native_windows_test.go answers that first), with --stop it runs the real stop.
func init() {
	base := os.Getenv(strayRole)
	if base == "" || len(os.Args) < 3 || os.Args[1] != "daemon" {
		return
	}
	if os.Args[len(os.Args)-1] == "--stop" {
		statedir.SetBaseForTest(base, base)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := StopSessionsChildren(ctx); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	time.Sleep(3 * time.Minute)
	os.Exit(0)
}

// A sessions process of an earlier build, whose pid file is gone and whose pb an update or install has since
// replaced, is still ended by --stop. Another program of the same pb and a pb of another folder are left alone.
func TestStopSessionsEndsAnUnlistedOwnerOfAReplacedPB(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	name := "pb"
	if runtime.GOOS == "windows" {
		name = "pb.exe"
	}
	installed, elsewhere := filepath.Join(root, "bin", name), filepath.Join(root, "other", name)
	strayCopy(t, installed)
	strayCopy(t, elsewhere)
	stray := strayStart(t, installed, root, "daemon", "__sessions")
	other := strayStart(t, installed, root, "daemon", "__host")
	foreign := strayStart(t, elsewhere, root, "daemon", "__sessions")

	if runtime.GOOS == "windows" { // a running image is moved aside, as pb install does
		if err := os.Rename(installed, filepath.Join(root, "bin", ".pb.exe.pb-install-previous")); err != nil {
			t.Fatal(err)
		}
		strayCopy(t, installed)
	} else { // renamed over, as an update does
		strayCopy(t, installed+".new")
		if err := os.Rename(installed+".new", installed); err != nil {
			t.Fatal(err)
		}
	}
	stop := exec.Command(installed, "daemon", "__sessions", "--stop")
	stop.Env = append(os.Environ(), strayRole+"="+root)
	if output, err := stop.CombinedOutput(); err != nil {
		t.Fatalf("--stop: %v\n%s", err, output)
	}
	select {
	case <-stray:
	case <-time.After(10 * time.Second):
		t.Fatal("the unlisted sessions process is still running after --stop")
	}
	for what, exited := range map[string]<-chan struct{}{"the host process": other, "another folder's pb": foreign} {
		select {
		case <-exited:
			t.Errorf("%s was ended", what)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func strayCopy(t *testing.T, target string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(out, source)
	if closeErr := out.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
}

func strayStart(t *testing.T, image, base string, args ...string) <-chan struct{} {
	t.Helper()
	command := exec.Command(image, args...)
	command.Env = append(os.Environ(), strayRole+"="+base)
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = command.Wait(); close(exited) }()
	t.Cleanup(func() { _ = command.Process.Kill(); <-exited })
	return exited
}
