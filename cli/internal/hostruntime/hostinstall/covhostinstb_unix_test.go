//go:build linux || darwin

package hostinstall

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

func covHostInstBStubStatusCall(t *testing.T, fake func(context.Context, adminapi.Request) (adminapi.Response, error)) {
	t.Helper()
	original := adminStatusCall
	adminStatusCall = fake
	t.Cleanup(func() { adminStatusCall = original })
}

// Every real install and uninstall runs on defaultUnixHost's wiring: its platform paths, bounds and function
// fields must be the production ones, not merely non-nil, and its stop/clean closures must be bound to the
// binary the service runs.
func TestCovHostInstBDefaultUnixHostWiringMatchesThePlatform(t *testing.T) {
	h := defaultUnixHost()
	if h.platform != runtime.GOOS {
		t.Fatalf("platform = %q, want %q", h.platform, runtime.GOOS)
	}
	if want := service.PaperboatdServiceBinary(runtime.GOOS); h.binary != want {
		t.Fatalf("binary = %q, want %q", h.binary, want)
	}
	if h.readyWait != 90*time.Second {
		t.Fatalf("readyWait = %v, want 90s", h.readyWait)
	}
	if h.stopWait != 5*time.Second {
		t.Fatalf("stopWait = %v, want 5s", h.stopWait)
	}
	if h.manDir != ManualDirectory {
		t.Fatalf("manDir = %q, want ManualDirectory %q", h.manDir, ManualDirectory)
	}
	if h.run == nil || h.ready == nil || h.now == nil || h.ensure == nil ||
		h.readExecutable == nil || h.readInstall == nil || h.processes == nil || h.signal == nil ||
		h.stopSessions == nil || h.cleanHome == nil {
		t.Fatal("defaultUnixHost left a function field nil")
	}
	wiring := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"run", reflect.ValueOf(h.run).Pointer(), reflect.ValueOf(runCommand).Pointer()},
		{"ready", reflect.ValueOf(h.ready).Pointer(), reflect.ValueOf(hostReady).Pointer()},
		{"ensure", reflect.ValueOf(h.ensure).Pointer(), reflect.ValueOf(statedir.Ensure).Pointer()},
		{"readExecutable", reflect.ValueOf(h.readExecutable).Pointer(), reflect.ValueOf(readSuppliedExecutable).Pointer()},
		{"readInstall", reflect.ValueOf(h.readInstall).Pointer(), reflect.ValueOf(statedir.ReadInstall).Pointer()},
		{"processes", reflect.ValueOf(h.processes).Pointer(), reflect.ValueOf(installedProcesses).Pointer()},
		{"signal", reflect.ValueOf(h.signal).Pointer(), reflect.ValueOf(syscall.Kill).Pointer()},
	}
	for _, tc := range wiring {
		if tc.got != tc.want {
			t.Errorf("%s wiring does not point at the production function", tc.name)
		}
	}
	if runtime.GOOS == "darwin" {
		if h.link != service.PaperboatdBinary {
			t.Errorf("link = %q, want %q", h.link, service.PaperboatdBinary)
		}
		if h.unitPath != service.PaperboatdLaunchdPath {
			t.Errorf("unitPath = %q, want %q", h.unitPath, service.PaperboatdLaunchdPath)
		}
		if h.launchdDisabled == nil {
			t.Error("launchdDisabled is nil on darwin")
		}
		if h.managedUnit {
			t.Error("managedUnit is true on darwin, want false")
		}
	} else {
		if h.link != "" {
			t.Errorf("link = %q, want empty on linux", h.link)
		}
		if h.unitPath != service.PaperboatdSystemdPath {
			t.Errorf("unitPath = %q, want %q", h.unitPath, service.PaperboatdSystemdPath)
		}
		if h.launchdDisabled != nil {
			t.Error("launchdDisabled is set on linux, want nil")
		}
		if want := systemdRunning(); h.managedUnit != want {
			t.Errorf("managedUnit = %v, want systemdRunning() = %v", h.managedUnit, want)
		}
	}

	before := time.Now()
	now := h.now()
	after := time.Now()
	if now.Before(before) || now.After(after) {
		t.Fatalf("now() = %v, want a time between %v and %v", now, before, after)
	}
	if err := h.run(context.Background(), "/bin/sh", "-c", "true"); err != nil {
		t.Fatalf("run(true) = %v, want nil", err)
	}
	if err := h.run(context.Background(), "/bin/sh", "-c", "printf covhostinstb-out; exit 3"); err == nil ||
		!strings.Contains(err.Error(), "exit status 3") || !strings.Contains(err.Error(), "covhostinstb-out") {
		t.Fatalf("run(exit 3) = %v, want its exit status and output", err)
	}

	readyResult, err := json.Marshal(adminapi.Status{Online: true, HostReady: true})
	if err != nil {
		t.Fatal(err)
	}
	var covHostInstBGotOp adminapi.Op
	covHostInstBStubStatusCall(t, func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		covHostInstBGotOp = request.Op
		return adminapi.Response{OK: true, Result: json.RawMessage(readyResult)}, nil
	})
	if err := h.ready(context.Background()); err != nil {
		t.Fatalf("ready over a ready status = %v, want nil", err)
	}
	if covHostInstBGotOp != adminapi.OpStatus {
		t.Fatalf("ready asked for op %q, want %q", covHostInstBGotOp, adminapi.OpStatus)
	}

	if _, err := os.Lstat(h.binary); errors.Is(err, os.ErrNotExist) {
		// The stop/clean closures captured h.binary: with it missing, stopping sessions is a no-op and
		// cleaning the home fails naming that binary (runAsLoginUser refuses before any lookup or exec).
		if err := h.stopSessions(context.Background(), statedir.Install{}); err != nil {
			t.Fatalf("stopSessions over a missing binary = %v, want nil", err)
		}
		if err := h.cleanHome(context.Background(), statedir.Install{}); err == nil ||
			!strings.Contains(err.Error(), h.binary+" is missing") {
			t.Fatalf("cleanHome over a missing binary = %v, want an error naming %s", err, h.binary)
		}
	}
}

// hostReady is install's readiness verdict per poll: a transport failure passes through untouched, a refusal
// is surfaced, a malformed status is wrapped as "paperboatd status:", and the ready verdict itself comes
// from readyFrom applied to the unmarshalled status.
func TestCovHostInstBHostReadySurfacesRefusalsAndBadStatus(t *testing.T) {
	readyResult, err := json.Marshal(adminapi.Status{Online: true, HostReady: true})
	if err != nil {
		t.Fatal(err)
	}
	offlineResult, err := json.Marshal(adminapi.Status{Online: false})
	if err != nil {
		t.Fatal(err)
	}
	notReadyResult, err := json.Marshal(adminapi.Status{Online: true})
	if err != nil {
		t.Fatal(err)
	}
	covHostInstBCallErr := errors.Join(adminapi.ErrUnavailable, errors.New("covhostinstb dial failed"))

	cases := []struct {
		name         string
		response     adminapi.Response
		callErr      error
		wantNil      bool
		wantExact    string
		wantPrefix   string
		wantContains string
		wantIs       error
	}{
		{name: "ready", response: adminapi.Response{OK: true, Result: json.RawMessage(readyResult)}, wantNil: true},
		{name: "offline machine", response: adminapi.Response{OK: true, Result: json.RawMessage(offlineResult)}, wantNil: true},
		{name: "online but host not ready", response: adminapi.Response{OK: true, Result: json.RawMessage(notReadyResult)}, wantExact: "the Paperboat service is running but its host process is not ready yet"},
		{name: "garbage result", response: adminapi.Response{OK: true, Result: json.RawMessage(`["covhostinstb"]`)}, wantPrefix: "paperboatd status: ", wantContains: "cannot unmarshal array into Go value of type adminapi.Status"},
		{name: "refusal", response: adminapi.Response{OK: false, Error: "covhostinstb refusal"}, wantExact: "paperboatd: covhostinstb refusal"},
		{name: "call failure wins over a ready-looking answer", response: adminapi.Response{OK: true, Result: json.RawMessage(readyResult)}, callErr: covHostInstBCallErr, wantIs: adminapi.ErrUnavailable, wantContains: "covhostinstb dial failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			var gotCtx context.Context
			var gotRequest adminapi.Request
			covHostInstBStubStatusCall(t, func(ctx context.Context, request adminapi.Request) (adminapi.Response, error) {
				calls++
				gotCtx = ctx
				gotRequest = request
				return tc.response, tc.callErr
			})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			err := hostReady(ctx)
			if calls != 1 {
				t.Fatalf("status call ran %d times, want 1", calls)
			}
			if gotCtx != ctx {
				t.Fatal("status call got a different context than hostReady's caller passed")
			}
			if gotRequest.Op != adminapi.OpStatus {
				t.Fatalf("status call op = %q, want %q", gotRequest.Op, adminapi.OpStatus)
			}
			if len(gotRequest.Args) != 0 {
				t.Fatalf("status call args = %q, want none", gotRequest.Args)
			}
			if tc.wantNil {
				if err != nil {
					t.Fatalf("hostReady = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatal("hostReady = nil, want an error")
			}
			if tc.wantExact != "" && err.Error() != tc.wantExact {
				t.Fatalf("hostReady error = %q, want %q", err.Error(), tc.wantExact)
			}
			if tc.wantPrefix != "" && !strings.HasPrefix(err.Error(), tc.wantPrefix) {
				t.Fatalf("hostReady error = %q, want prefix %q", err.Error(), tc.wantPrefix)
			}
			if tc.wantContains != "" && !strings.Contains(err.Error(), tc.wantContains) {
				t.Fatalf("hostReady error = %q, want it to contain %q", err.Error(), tc.wantContains)
			}
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Fatalf("hostReady error = %v, want errors.Is %v", err, tc.wantIs)
			}
		})
	}
}
