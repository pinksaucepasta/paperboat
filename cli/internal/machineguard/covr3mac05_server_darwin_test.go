//go:build darwin

package machineguard

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
)

// The refusal at server_darwin.go:54-55 precedes any alias or socket work: an address
// outside the protected range (or the gateway address with an unusable port, or no
// port at all) must be refused with that exact error and no listener. 127.0.0.1:0 is
// the telling case: the canonical-alias shortcut (protection_darwin.go:83) would let
// it through to a bind if the validation were dropped.
func TestCovR3Mac05ListenProtectedRefusesBadAddresses(t *testing.T) {
	for _, address := range []string{"127.100.0.4", "10.0.0.1:80", "127.0.0.1:0", "127.100.0.1:65536"} {
		listener, err := listenProtected(context.Background(), address, machineloopback.DefaultCIDR)
		if listener != nil {
			listener.Close()
			t.Fatalf("address %q: listener = %v, want nil refusal", address, listener)
		}
		if err == nil || err.Error() != "invalid protected listener address" {
			t.Fatalf("address %q: err = %v, want %q", address, err, "invalid protected listener address")
		}
	}
}

// darwinRun feeds its input to the program's stdin, and on failure names the program
// and strips pf's ALTQ banner, which is printed on every call and never the cause.
func TestCovR3Mac05DarwinRunFeedsStdinAndStripsPFNoiseOnError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	output, err := darwinRun(ctx, "hello", "/bin/cat")
	if err != nil {
		t.Fatal(err)
	}
	if string(output) != "hello" {
		t.Fatalf("cat output = %q, want the stdin input %q", output, "hello")
	}

	for _, script := range []string{
		`printf 'No ALTQ support in kernel\nboom'; exit 3`,
		`printf 'ALTQ related functions disabled\nboom2'; exit 3`,
	} {
		output, err := darwinRun(ctx, "", "/bin/sh", "-c", script)
		if output != nil {
			t.Fatalf("script %q: output = %q, want nil on failure", script, output)
		}
		if err == nil || !strings.Contains(err.Error(), "sh failed") || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("script %q: err = %v, want the named program failure carrying its output", script, err)
		}
		if strings.Contains(err.Error(), "ALTQ") {
			t.Fatalf("script %q: err keeps the pf ALTQ banner: %v", script, err)
		}
	}
}

// FailClosed (server_darwin.go:225-227) is only a composition: the default state
// directory, the default loopback CIDR, and no leases, handed to applyPolicy with
// the caller's context. Swapping the applyPolicy seam proves the composition
// without touching pf.
func TestCovR3Mac05FailClosedAppliesDefaultBlockOnlyPolicy(t *testing.T) {
	sentinel := errors.New("covR3mac05 policy sentinel")
	var gotCtx context.Context
	var gotCfg Config
	var gotLeases []*guardedLease
	called := 0
	previous, previousMake := applyPolicy, makeStateDir
	t.Cleanup(func() { applyPolicy, makeStateDir = previous, previousMake })
	made := ""
	makeStateDir = func(path string, mode os.FileMode) error {
		if mode != 0700 {
			t.Errorf("state directory mode = %o, want 700", mode)
		}
		made = path
		return nil
	}
	applyPolicy = func(ctx context.Context, cfg Config, leases []*guardedLease) error {
		// A fresh Mac: paperboatd's first FailClosed runs before Serve, and enabling PF writes pf-enable-token there.
		if made != cfg.StateDir {
			t.Errorf("applyPolicy ran before the state directory %q was made (made %q)", cfg.StateDir, made)
		}
		called++
		gotCtx, gotCfg, gotLeases = ctx, cfg, leases
		return sentinel
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := FailClosed(ctx); !errors.Is(err, sentinel) {
		t.Fatalf("FailClosed err = %v, want the applyPolicy sentinel", err)
	}
	if called != 1 {
		t.Fatalf("applyPolicy called %d times, want exactly once", called)
	}
	if gotCtx != ctx {
		t.Fatalf("applyPolicy ctx = %v, want the caller's context", gotCtx)
	}
	if gotCfg.StateDir != DefaultStateDir {
		t.Fatalf("StateDir = %q, want %q", gotCfg.StateDir, DefaultStateDir)
	}
	if gotCfg.LoopbackCIDR != machineloopback.DefaultCIDR {
		t.Fatalf("LoopbackCIDR = %q, want %q", gotCfg.LoopbackCIDR, machineloopback.DefaultCIDR)
	}
	if gotLeases != nil {
		t.Fatalf("leases = %v, want nil: fail-closed installs the block-only policy", gotLeases)
	}
}
