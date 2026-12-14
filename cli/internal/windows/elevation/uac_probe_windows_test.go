//go:build windows

package elevation

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The UAC probe proves RerunElevated + WatchElevatingParent across a real medium-to-high UAC elevation, which CI
// cannot (its runners are already elevated). By hand only: started unelevated (medium integrity) as
//
//	elevation.test.exe -test.run=TestUACProbeParent <log dir> <kill|cancel|success>
//
// it re-runs this test binary through UAC as TestUACProbeChild and both log to <log dir>. Without the arguments both
// skip. kill: the caller is killed from outside, the child must stop; cancel: the caller's 5 s bound ends it, the child
// must stop; success: the child finishes after 3 s and the caller reads its exit code.
func uacProbeArgs(t *testing.T) (dir, mode string) {
	if flag.NArg() != 2 {
		t.Skip("UAC probe: run by hand with <log dir> <kill|cancel|success>")
	}
	return flag.Arg(0), flag.Arg(1)
}

func uacProbeLog(dir, name, format string, args ...any) {
	file, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	fmt.Fprintf(file, "%s pid=%d integrity=%s elevated=%v %s\n", time.Now().Format("15:04:05.000"), os.Getpid(),
		ownIntegrity(), IsCurrentProcessElevated(), fmt.Sprintf(format, args...))
}

// ownIntegrity is this process's mandatory label (S-1-16-8192 Medium, S-1-16-12288 High).
func ownIntegrity() string {
	token := windows.GetCurrentProcessToken()
	var size uint32
	_ = windows.GetTokenInformation(token, windows.TokenIntegrityLevel, nil, 0, &size)
	buffer := make([]byte, size)
	if size == 0 || windows.GetTokenInformation(token, windows.TokenIntegrityLevel, &buffer[0], size, &size) != nil {
		return "unknown"
	}
	return (*windows.Tokenmandatorylabel)(unsafe.Pointer(&buffer[0])).Label.Sid.String()
}

func TestUACProbeParent(t *testing.T) {
	dir, mode := uacProbeArgs(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if mode == "cancel" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}
	uacProbeLog(dir, "parent.log", "start mode=%s", mode)
	code, err := RerunElevated(ctx, executable, []string{"-test.run=TestUACProbeChild", dir, mode})
	uacProbeLog(dir, "parent.log", "returned code=%d err=%v", code, err)
}

func TestUACProbeChild(t *testing.T) {
	dir, mode := uacProbeArgs(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	WatchElevatingParent(cancel)
	uacProbeLog(dir, "child.log", "start mode=%s", mode)
	hold := 120 * time.Second
	if mode == "success" {
		hold = 3 * time.Second
	}
	select {
	case <-ctx.Done():
		uacProbeLog(dir, "child.log", "cancelled: the caller ended")
	case <-time.After(hold):
		uacProbeLog(dir, "child.log", "finished after %s", hold)
	}
}
