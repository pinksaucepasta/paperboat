//go:build linux || darwin

package hostruntimecmd

import (
	"bytes"
	"context"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workloadbridge"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// publishFakeOwner publishes an owner descriptor for generation and serves its bridge; retire is that owner's answer.
func publishFakeOwner(t *testing.T, generation string, retire func(context.Context) error) {
	t.Helper()
	d := sessionowner.Descriptor{
		Schema: sessionowner.Schema, Generation: generation, Instance: sessionowner.SessionsInstance,
		Source: installsource.Source{Version: "test", Platform: runtime.GOOS, Architecture: runtime.GOARCH,
			SHA256: strings.Repeat("a", 64), Length: 1, Distribution: installsource.Custom},
		Executable: "/bin/sh", RuntimeRoot: statedir.RuntimeDir(), Endpoint: sessionowner.SessionsEndpoint(generation),
		UID: os.Geteuid(), GID: os.Getegid(), Workspace: t.TempDir(), Shell: "/bin/sh",
	}
	if err := os.MkdirAll(d.RuntimeRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := prepareSessionsEndpoint(d); err != nil {
		t.Fatal(err)
	}
	if err := sessionowner.PublishSessions(d); err != nil {
		t.Fatal(err)
	}
	token, err := sessionowner.ReadCapability(d)
	if err != nil {
		t.Fatal(err)
	}
	server := &workloadbridge.Server{
		Endpoint: d.Endpoint, Token: token, Sessions: struct{ session.Service }{}, SessionOnly: true, Retire: retire,
		Identity: &workloadbridge.OwnerIdentity{Schema: sessionowner.Schema, Generation: generation, ExecutableSHA256: d.Source.SHA256},
		Fence: func() hostdproto.Status {
			return hostdproto.Status{State: hostdproto.StateActive, WorkerID: generation, Epoch: 1}
		},
		AcquireActive: func(string, uint64) (func(), error) { return func() {}, nil },
		Ready:         make(chan error, 1), MaximumConcurrent: 4,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	if err := <-server.Ready; err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); <-done })
}

// A sessions child retires the owners of other versions: an idle one is retired over its private bridge and its
// descriptor goes; one with a live terminal (ErrUpdateBusy) is left running and published.
func TestRetireOtherSessionsRetiresIdleAndKeepsBusy(t *testing.T) {
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), shorttemp.Dir(t)))
	idle, busy, self := strings.Repeat("1", 32), strings.Repeat("2", 32), strings.Repeat("3", 32)
	var mu sync.Mutex
	var retired []string
	publishFakeOwner(t, idle, func(context.Context) error { mu.Lock(); retired = append(retired, "idle"); mu.Unlock(); return nil })
	publishFakeOwner(t, busy, func(context.Context) error {
		mu.Lock()
		retired = append(retired, "busy")
		mu.Unlock()
		return session.ErrUpdateBusy
	})
	var stderr bytes.Buffer
	retireOtherSessions(t.Context(), self, &stderr)
	mu.Lock()
	defer mu.Unlock()
	if len(retired) != 2 || stderr.Len() != 0 {
		t.Fatalf("retire calls %v, stderr %q", retired, stderr.String())
	}
	if _, err := os.Stat(sessionowner.SessionsDescriptorPath(idle)); !os.IsNotExist(err) {
		t.Fatalf("the retired owner's descriptor is still published: %v", err)
	}
	if _, err := os.Stat(sessionowner.SessionsDescriptorPath(busy)); err != nil {
		t.Fatalf("the busy owner's descriptor was removed: %v", err)
	}
}
