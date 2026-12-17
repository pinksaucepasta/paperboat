//go:build darwin || linux

package hostruntimecmd

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

func covR2WorkerHostdConfig(t *testing.T) HostChildHostd {
	t.Helper()
	root := shorttemp.Dir(t)
	return HostChildHostd{
		Socket:     filepath.Join(root, "hostd.sock"),
		StateDir:   filepath.Join(root, "state"),
		Executable: filepath.Join(root, "pb"),
		Token:      bytes.Repeat([]byte{0x52}, 32),
	}
}

// The work socket gets the owner only once its lifecycle capability is bound: a hostd that fails before (here at the
// runtime listener) never publishes it, so no gate call reaches a worker without the capability.
func TestCovR2WorkerRunHostChildHostdDoesNotStoreOwnerBeforeItsCapability(t *testing.T) {
	t.Setenv(hostruntime.GoodbyeFileEnv, "")
	owner := &hostruntime.ProcessOwner{}
	previous := newProductionOwner
	factoryCalls := 0
	environNil := true
	newProductionOwner = func(_ context.Context, _ string, environ func(string) string) (*hostruntime.ProcessOwner, error) {
		factoryCalls++
		environNil = environ == nil
		return owner, nil
	}
	t.Cleanup(func() { newProductionOwner = previous })

	ownerCalls := 0
	config := covR2WorkerHostdConfig(t)
	config.Owner = func(HostChildWork) { ownerCalls++ }
	var output bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := RunHostChildHostd(ctx, &output, config)
	if err == nil {
		t.Fatal("RunHostChildHostd with an empty runtime address succeeded, want the loopback refusal")
	}
	if !strings.Contains(err.Error(), "hostd runtime address is not a loopback address") {
		t.Fatalf("err = %v, want the empty-runtime-address refusal", err)
	}
	if factoryCalls != 1 || environNil {
		t.Fatalf("production owner factory calls = %d environNil = %v, want one call with an environment", factoryCalls, environNil)
	}
	if ownerCalls != 0 {
		t.Fatalf("config.Owner calls = %d before the capability was bound, want 0", ownerCalls)
	}
	if output.Len() != 0 {
		t.Fatalf("output = %q, want no readiness claim", output.String())
	}
}

func TestCovR2WorkerRunHostChildHostdDoesNotStoreOwnerOnFactoryFailure(t *testing.T) {
	t.Setenv(hostruntime.GoodbyeFileEnv, "")
	factoryErr := errors.New("cov production owner failure")
	previous := newProductionOwner
	newProductionOwner = func(context.Context, string, func(string) string) (*hostruntime.ProcessOwner, error) {
		return nil, factoryErr
	}
	t.Cleanup(func() { newProductionOwner = previous })

	ownerCalls := 0
	config := covR2WorkerHostdConfig(t)
	config.Owner = func(HostChildWork) { ownerCalls++ }
	var output bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := RunHostChildHostd(ctx, &output, config)
	if !errors.Is(err, factoryErr) {
		t.Fatalf("err = %v, want the production owner factory failure", err)
	}
	if !strings.Contains(err.Error(), "hostd initialization failed") {
		t.Fatalf("err = %v, want the hostd initialization refusal", err)
	}
	if ownerCalls != 0 {
		t.Fatalf("config.Owner calls = %d on factory failure, want 0", ownerCalls)
	}
	if output.Len() != 0 {
		t.Fatalf("output = %q, want no readiness claim", output.String())
	}
}
