//go:build linux

package sessionowner

import (
	"context"
	"errors"
	"fmt"
	runtimeconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workloadbridge"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Exercise the actual authenticated reader and router: stopped history must
// participate in global name/ID admission without reopening its native owner.
func TestArchivedHistoryAdmitsNewTerminalWithoutNativeStartup(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root-owned catalog fixture")
	}
	root, e := os.MkdirTemp("/var/lib", "pb-archive-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(root)
	self, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	image, e := os.ReadFile(self)
	if e != nil {
		t.Fatal(e)
	}
	pin := filepath.Join(root, "pb")
	if e = os.WriteFile(pin, image, 0755); e != nil {
		t.Fatal(e)
	}
	source, e := installsource.Inspect(pin, "qualification", installsource.Custom)
	if e != nil {
		t.Fatal(e)
	}
	runtimeRoot := filepath.Join(root, "runtime")
	if e = os.Mkdir(runtimeRoot, 0700); e != nil {
		t.Fatal(e)
	}
	// Publish through the real PublishSessions (report T5(3)): statedir points at this fixture, so the
	// catalog is the production SessionsCatalogRoot under it.
	restore := statedir.SetBaseForTest(filepath.Join(root, "state"), filepath.Join(root, "run"))
	t.Cleanup(restore)
	catalog := Catalog{Root: SessionsCatalogRoot(), Maximum: 4}
	oldRun := filepath.Join(root, "old-run")
	if e = os.Mkdir(oldRun, 0700); e != nil {
		t.Fatal(e)
	}
	old := Descriptor{Schema: Schema, Generation: generation(1), Instance: "archive-test", Source: source, Executable: pin, RuntimeRoot: runtimeRoot, InitialStore: true, Endpoint: filepath.Join(oldRun, "control.sock"), UID: 0, GID: os.Getgid(), Workspace: root, Shell: "/bin/sh"}
	active := old
	active.Generation = generation(2)
	active.InitialStore = false
	active.Endpoint = filepath.Join(root, "active.sock")
	active.Source.Version = "current-qualification"
	active.Executable = filepath.Join(root, "current-pb")
	if e = os.WriteFile(active.Executable, image, 0755); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, d := range []Descriptor{old, active} {
		if e = PublishSessions(d); e != nil {
			t.Fatal(e)
		}
	}
	durable, e := store.Open(ctx, store.Config{Root: old.StoreRoot()})
	if e != nil {
		t.Fatal(e)
	}
	record := store.Session{ID: "closed-history", Name: "reserved-name", CWD: root, Columns: 80, Rows: 24, State: "closed", Generation: 1}
	if e = durable.CreateSession(ctx, record); e != nil {
		t.Fatal(e)
	}
	if e = durable.Close(); e != nil {
		t.Fatal(e)
	}
	reader, e := NewArchiveReader(catalog.Root, active)
	if e != nil {
		t.Fatal(e)
	}
	manager, workspace, shell := newRouterTestManager(t)
	token, e := ReadCapability(active)
	if e != nil {
		t.Fatal(e)
	}
	defer clear(token)
	server := &workloadbridge.Server{Endpoint: active.Endpoint, Token: token, Sessions: manager, SessionOnly: true, ArchiveMetadata: reader, Identity: &workloadbridge.OwnerIdentity{Schema: Schema, Generation: active.Generation, ExecutableSHA256: source.SHA256}, MaximumConcurrent: 8, Ready: make(chan error, 1), Fence: func() hostdproto.Status {
		return hostdproto.Status{State: hostdproto.StateActive, WorkerID: active.Generation, Epoch: 1}
	}, AcquireActive: func(string, uint64) (func(), error) { return func() {}, nil }}
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	if e = <-server.Ready; e != nil {
		t.Fatal(e)
	}
	defer func() {
		cancel()
		if e := <-done; e != nil {
			t.Error(e)
		}
	}()
	connections, e := NewConnections(ctx, catalog, active, func(context.Context, string) error { return errors.New("unexpected archived native startup") }, 4)
	if e != nil {
		t.Fatal(e)
	}
	defer connections.Close()
	remote, e := connections.Service()
	if e != nil {
		t.Fatal(e)
	}
	// Both cold and indexed inventory reads must fit their request budget
	// without starting an archived native owner.
	for _, indexed := range []bool{false, true} {
		observed, err := remote.Snapshot(record.ID)
		if err != nil || observed.ID != record.ID || observed.State != session.Closed {
			t.Fatalf("archived snapshot indexed=%t: state=%s error=%v", indexed, observed.State, err)
		}
	}
	if _, err := remote.SnapshotAtGeneration(record.ID, record.Generation+1); !errors.Is(err, session.ErrStaleGeneration) {
		t.Fatalf("archived snapshot lost generation fencing: %v", err)
	}
	snapshots := remote.List()
	if len(snapshots) != 1 || snapshots[0].ID != record.ID || snapshots[0].State != session.Closed {
		t.Fatalf("closed history unavailable: count=%d error=%v", len(snapshots), remote.LastError())
	}
	if _, e = remote.Create(ctx, session.CreateRequest{ID: "same-name", Name: record.Name, Command: routerShellCommand(shell, workspace, "exec sleep 60")}); e != nil {
		t.Fatalf("the name of a closed terminal refused a new one: %v", e)
	}
	created, e := remote.Create(ctx, session.CreateRequest{ID: "new-terminal", Name: "fresh-name", Command: routerShellCommand(shell, workspace, "exec sleep 60")})
	if e != nil {
		t.Fatal(e)
	}
	if created.State != session.Running {
		t.Fatalf("new terminal state=%s", created.State)
	}
	if _, e = remote.Close(ctx, created.ID); e != nil {
		t.Fatal(e)
	}
	unlock, e := LockStore(old)
	if e != nil {
		t.Fatal(e)
	}
	metadata, e := reader(ctx, old.Generation, true)
	if e != nil || metadata.Available {
		t.Fatalf("live owner metadata admitted: %v", e)
	}
	if e = unlock(); e != nil {
		t.Fatal(e)
	}
	// Closed terminals stay in the history: more of them than may run at once must not make it unreadable.
	if durable, e = store.Open(ctx, store.Config{Root: old.StoreRoot()}); e != nil {
		t.Fatal(e)
	}
	for i := range runtimeconfig.DefaultResources.MaxSessions {
		record.ID, record.Name = fmt.Sprintf("closed-%d", i), fmt.Sprintf("closed-%d", i)
		if e = durable.CreateSession(ctx, record); e != nil {
			t.Fatal(e)
		}
	}
	if e = durable.Close(); e != nil {
		t.Fatal(e)
	}
	if metadata, e = reader(ctx, old.Generation, true); e != nil || len(metadata.Snapshots) != runtimeconfig.DefaultResources.MaxSessions+1 {
		t.Fatalf("long history: %d sessions, %v", len(metadata.Snapshots), e)
	}
	foreign := old
	foreign.Generation = generation(3)
	foreign.UID = 1
	foreign.RuntimeRoot = filepath.Join(root, "foreign-runtime")
	if e = os.Mkdir(foreign.RuntimeRoot, 0700); e != nil {
		t.Fatal(e)
	}
	if e = os.Chown(foreign.RuntimeRoot, foreign.UID, foreign.GID); e != nil {
		t.Fatal(e)
	}
	foreign.InitialStore = false
	foreign.Endpoint = filepath.Join(root, "foreign.sock")
	if e = PublishSessions(foreign); e != nil {
		t.Fatal(e)
	}
	if _, e = reader(ctx, foreign.Generation, false); !errors.Is(e, ErrInvalid) {
		t.Fatalf("foreign account read accepted: %v", e)
	}
	canceled, stop := context.WithCancel(ctx)
	stop()
	if _, e = reader(canceled, old.Generation, false); !errors.Is(e, context.Canceled) {
		t.Fatalf("canceled archive read: %v", e)
	}
}
