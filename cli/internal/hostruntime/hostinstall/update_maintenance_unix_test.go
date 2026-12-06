//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

func TestSuppliedMaintenanceBoundary(t *testing.T) {
	root, rootErr := os.MkdirTemp("/tmp", "pbsup-")
	if rootErr != nil {
		t.Fatal(rootErr)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	token := make([]byte, 32)
	socket := filepath.Join(root, "h.sock")
	tokenPath := filepath.Join(root, "token")
	if err := os.WriteFile(tokenPath, token, 0600); err != nil {
		t.Fatal(err)
	}
	server, err := hostdproto.NewServer(hostdproto.SocketConfig{SocketPath: socket, StatePath: filepath.Join(root, "state", "fence.json"), UID: os.Getuid(), GID: os.Getgid(), Token: token, APIMin: 1, APIMax: 1, Workloads: func() hostdproto.WorkloadStatus { return hostdproto.WorkloadStatus{Generation: 1, Protected: 1} }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	client, err := hostdproto.NewClient(socket, token, time.Second, "")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		if _, err = client.Active(context.Background()); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	if _, err = PrepareSuppliedMaintenance(context.Background(), socket, tokenPath, false, ""); !errors.Is(err, hostdproto.ErrMaintenanceBusy) {
		t.Fatalf("ordinary replacement protected workload error=%v", err)
	}
	abort, err := PrepareSuppliedMaintenance(context.Background(), socket, tokenPath, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = PrepareSuppliedMaintenance(context.Background(), socket, tokenPath, true, ""); !errors.Is(err, hostdproto.ErrMaintenanceBusy) {
		t.Fatalf("concurrent maintenance accepted: %v", err)
	}
	abort()
	abort, err = PrepareSuppliedMaintenance(context.Background(), socket, tokenPath, true, "")
	if err != nil {
		t.Fatal("abort did not reopen admission", err)
	}
	abort()
	wrongToken := append([]byte(nil), token...)
	wrongToken[0] = 1
	if err = os.WriteFile(tokenPath, wrongToken, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = PrepareSuppliedMaintenance(context.Background(), socket, tokenPath, true, ""); err == nil {
		t.Fatal("incorrect installation capability accepted")
	}
}

// Device finding: pb update --from with a 45s exec running failed with the
// "approve administrator access" text instead of the busy outcome, because the
// bounded wait for running work ended as a bare client timeout.
func TestSuppliedMaintenanceWaitTimeoutIsTheBusyOutcome(t *testing.T) {
	root, rootErr := os.MkdirTemp("/tmp", "pbbusy-")
	if rootErr != nil {
		t.Fatal(rootErr)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	token := make([]byte, 32)
	socket := filepath.Join(root, "h.sock")
	tokenPath := filepath.Join(root, "token")
	if err := os.WriteFile(tokenPath, token, 0600); err != nil {
		t.Fatal(err)
	}
	// Owner state that is slow to settle keeps maintenance past the wait bound.
	settle := make(chan struct{})
	server, err := hostdproto.NewServer(hostdproto.SocketConfig{SocketPath: socket, StatePath: filepath.Join(root, "state", "fence.json"), UID: os.Getuid(), GID: os.Getgid(), Token: token, APIMin: 1, APIMax: 1,
		Workloads: func() hostdproto.WorkloadStatus { <-settle; return hostdproto.WorkloadStatus{Generation: 1} }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	defer func() { close(settle); cancel(); <-done }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		client, clientErr := hostdproto.NewClient(socket, token, time.Second, "")
		if clientErr == nil {
			if _, err = client.Active(context.Background()); err == nil {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	start := time.Now()
	_, err = prepareMaintenance(context.Background(), socket, tokenPath, false, 300*time.Millisecond, "")
	var busy *MaintenanceBusyTimeoutError
	if !errors.Is(err, hostdproto.ErrMaintenanceBusy) || !errors.As(err, &busy) || time.Since(start) > 3*time.Second {
		t.Fatalf("running work past the wait bound: err=%v after %s", err, time.Since(start))
	}
}

// With hostd stopped, `pb install` of the same build failed with "hostd lifecycle socket connection failed" and could
// not bring the machine back. A stopped hostd has nothing to admit; a running one is still asked.
func TestInstallSkipsMaintenanceAdmissionWhenHostdIsStopped(t *testing.T) {
	restore := hostdRunning
	t.Cleanup(func() { hostdRunning = restore })
	paths := installPaths{hostdSocket: filepath.Join(t.TempDir(), "hostd.sock"), hostdToken: filepath.Join(t.TempDir(), "hostd.token")}
	hostdRunning = func(context.Context, *service.Installer) (bool, error) { return false, nil }
	if abort, err := prepareInstallMaintenance(context.Background(), nil, paths, false, time.Second); err != nil || abort != nil {
		t.Fatalf("stopped hostd still required maintenance admission: %v", err)
	}
	hostdRunning = func(context.Context, *service.Installer) (bool, error) { return true, nil }
	if _, err := prepareInstallMaintenance(context.Background(), nil, paths, false, time.Second); err == nil {
		t.Fatal("a running hostd was not asked for maintenance admission")
	}
	hostdRunning = func(context.Context, *service.Installer) (bool, error) {
		return false, errors.New("service manager did not answer")
	}
	if _, err := prepareInstallMaintenance(context.Background(), nil, paths, false, time.Second); err == nil {
		t.Fatal("an unknown hostd state skipped maintenance admission")
	}
}

// Update matrix 12-05 S8 (macOS): a killed pb install's root step finished on its own and committed, but the hostd it
// started still held its startup fence when the rerun asked for maintenance, so the rerun failed "hostd owner
// maintenance is busy" (a retry ~30 s later passed). The rerun has hostd run its commit check first: the fence drops
// once that install committed and stays while it has not.
func TestInstallReleasesACommittedInstallsStartupFenceBeforeMaintenance(t *testing.T) {
	root, rootErr := os.MkdirTemp("/tmp", "pbfence-")
	if rootErr != nil {
		t.Fatal(rootErr)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	token := make([]byte, 32)
	paths := installPaths{hostdSocket: filepath.Join(root, "h.sock"), hostdToken: filepath.Join(root, "token")}
	if err := os.WriteFile(paths.hostdToken, token, 0600); err != nil {
		t.Fatal(err)
	}
	var committed atomic.Bool
	server, err := hostdproto.NewServer(hostdproto.SocketConfig{SocketPath: paths.hostdSocket, StatePath: filepath.Join(root, "state", "fence.json"), UID: os.Getuid(), GID: os.Getgid(), Token: token, APIMin: 1, APIMax: 1,
		MaintenancePending: true, VerifyMaintenanceCommitted: func(context.Context) error {
			if !committed.Load() {
				return hostdproto.ErrMaintenanceBusy
			}
			return nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	defer func() { cancel(); <-done }()
	client, err := hostdproto.NewClient(paths.hostdSocket, token, time.Second, "")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err = client.Active(context.Background()); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	restore := hostdRunning
	t.Cleanup(func() { hostdRunning = restore })
	hostdRunning = func(context.Context, *service.Installer) (bool, error) { return true, nil }

	// Not committed: the fence stays and admission refuses as before.
	releaseCommittedStartupFence(context.Background(), nil, paths)
	if _, err = prepareInstallMaintenance(context.Background(), nil, paths, false, time.Second); !errors.Is(err, hostdproto.ErrMaintenanceBusy) {
		t.Fatalf("an uncommitted install's fence was dropped: %v", err)
	}
	// Committed, as the killed install's root step left it: still fenced until hostd checks again.
	committed.Store(true)
	if _, err = prepareInstallMaintenance(context.Background(), nil, paths, false, time.Second); !errors.Is(err, hostdproto.ErrMaintenanceBusy) {
		t.Fatalf("precondition: a committed install's fence was already released: %v", err)
	}
	releaseCommittedStartupFence(context.Background(), nil, paths)
	abort, err := prepareInstallMaintenance(context.Background(), nil, paths, false, time.Second)
	if err != nil {
		t.Fatalf("the rerun was refused after the earlier install committed: %v", err)
	}
	if abort != nil {
		_ = abort()
	}

	// A stopped hostd is not asked (nothing to release, and no socket to wait on).
	hostdRunning = func(context.Context, *service.Installer) (bool, error) { return false, nil }
	stopped := installPaths{hostdSocket: filepath.Join(root, "missing.sock"), hostdToken: filepath.Join(root, "missing-token")}
	start := time.Now()
	releaseCommittedStartupFence(context.Background(), nil, stopped)
	if time.Since(start) > time.Second {
		t.Fatalf("a stopped hostd delayed the install by %s", time.Since(start))
	}
}

// The S8 rerun needs the fence released before its own journals exist: installWithIntent must call
// releaseCommittedStartupFence for a supplied install before lifecycle.Replace (which writes the lifecycle journal,
// the install journal and the native-install state). The full install needs root and real services, so this checks
// the call site itself.
func TestInstallReleasesTheStartupFenceBeforeItsOwnJournals(t *testing.T) {
	files := token.NewFileSet()
	parsed, err := parser.ParseFile(files, "install_unix.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var release, replace token.Pos
	gated := false
	for _, decl := range parsed.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "installWithIntent" {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.IfStmt:
				for _, stmt := range n.Body.List {
					if expr, ok := stmt.(*ast.ExprStmt); ok {
						if call, ok := expr.X.(*ast.CallExpr); ok {
							if ident, ok := call.Fun.(*ast.Ident); ok && ident.Name == "releaseCommittedStartupFence" {
								cond := types.ExprString(n.Cond)
								gated = strings.Contains(cond, "intent == unixSuppliedInstall")
							}
						}
					}
				}
			case *ast.CallExpr:
				switch fun := n.Fun.(type) {
				case *ast.Ident:
					if fun.Name == "releaseCommittedStartupFence" && release == token.NoPos {
						release = n.Pos()
					}
				case *ast.SelectorExpr:
					if fun.Sel.Name == "Replace" && types.ExprString(fun.X) == "lifecycle" && replace == token.NoPos {
						replace = n.Pos()
					}
				}
			}
			return true
		})
	}
	if release == token.NoPos || replace == token.NoPos || release > replace {
		t.Fatalf("installWithIntent must release the startup fence before lifecycle.Replace (release at %v, Replace at %v)", files.Position(release), files.Position(replace))
	}
	if !gated {
		t.Fatal("the startup fence release must be limited to supplied installs (intent == unixSuppliedInstall)")
	}
}
