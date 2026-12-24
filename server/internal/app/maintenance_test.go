package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/maintenance"
	"github.com/pinksaucepasta/paperboat/server/internal/workers"
	sharedmaintenance "github.com/pinksaucepasta/paperboat/shared/maintenance"
)

// Every kind of background work goes through the gate, a kind nobody decided about stops, and what goes on is this list.
func TestBackgroundWorkStopsUnlessItIsListed(t *testing.T) {
	if maintenanceWork["worker_added_later"] != maintenance.Stops {
		t.Fatal("work nobody decided about goes on during maintenance")
	}
	var runs []string
	for name, work := range maintenanceWork {
		if !slices.Contains(workers.ProgressNames(), name) {
			t.Errorf("%s is no worker", name)
		}
		if work == maintenance.Runs {
			runs = append(runs, name)
		}
	}
	slices.Sort(runs)
	if want := strings.Fields("worker_breakglass worker_edge_dns worker_installation_certificates worker_installation_updates worker_machine_events worker_maintenance worker_mint_withdrawals worker_node_capacity worker_operational_health worker_peer_policy worker_platform_certificates worker_server_names"); !slices.Equal(runs, want) {
		t.Errorf("work that goes on during maintenance = %v, want %v", runs, want)
	}
	source, err := os.ReadFile("app.go")
	if err != nil {
		t.Fatal(err)
	}
	_, list, found := strings.Cut(string(source), "progress.Gate = maintenanceGate(")
	if !found {
		t.Fatal("the workers are not gated")
	}
	// A worker named `observed` is wrapped where it is declared, which is where the gate applies.
	list = strings.ReplaceAll(list, "observed := observedWorker(", "")
	if strings.Count(list, "observed :=") != 0 {
		t.Error("`observed` is built outside observedWorker")
	}
	for _, added := range regexp.MustCompile(`append\(serverWorkers, (\S+)`).FindAllStringSubmatch(list, -1) {
		if !strings.HasPrefix(added[1], "observed") && !strings.HasPrefix(added[1], "progress.Gate(") {
			t.Errorf("a worker outside the gate: %s", added[0])
		}
	}
	// A paused worker is no failure in the servers' health.
	progress := workers.NewProgress(time.Minute)
	progress.Register("worker_machines")
	progress.Hold("worker_machines", true)
	if got := progress.Snapshot()[0]; !got.Healthy {
		t.Fatalf("a paused worker = %+v", got)
	}
	progress.Hold("worker_machines", false)
	if got := progress.Snapshot()[0]; got.Healthy || !got.Warming {
		t.Fatalf("a worker that runs again = %+v", got)
	}
}

func goneStore(t *testing.T) *db.DB {
	t.Helper()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: "postgres://nobody@127.0.0.1:1/none?sslmode=disable"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

// The proxy must keep sending requests to a server that has the answer but no database.
func TestAServerInMaintenanceIsReadyWithoutItsDatabase(t *testing.T) {
	store, dir := goneStore(t), t.TempDir()
	mode := maintenance.New(store, dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	checker := readinessChecker{db: store, maintenance: mode, draining: new(atomic.Bool)}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if checker.Ready(ctx) == nil {
		t.Fatal("ready without a database")
	}
	if err := maintenance.WriteFile(dir, maintenance.File{}); err != nil {
		t.Fatal(err)
	}
	_ = mode.Refresh(ctx)
	if err := checker.Ready(ctx); err != nil {
		t.Fatalf("in maintenance: %v", err)
	}
	checker.draining.Store(true)
	if checker.Ready(ctx) == nil {
		t.Fatal("a server that shuts down is ready")
	}
}

// A server that does not start says why nothing works while its machine is in maintenance, and only then.
func TestAServerThatDoesNotStartSaysSo(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	cfg := config.Default()
	cfg.HTTP.Address, cfg.StateDirectory = address, t.TempDir()
	broken := errors.New("no database")
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	start := func() (*App, error) { return nil, broken }
	if _, err = StartInMaintenance(context.Background(), cfg, quiet, start); !errors.Is(err, broken) {
		t.Fatalf("without maintenance: %v", err)
	}
	if err = maintenance.WriteFile(cfg.StateDirectory, maintenance.File{Notice: sharedmaintenance.Notice{Text: "Restoring."}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { _, err := StartInMaintenance(ctx, cfg, quiet, start); ended <- err }()
	get := func(path string) (int, []byte) {
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			response, err := http.Get("http://" + address + path)
			if err == nil {
				defer response.Body.Close()
				body, _ := io.ReadAll(response.Body)
				return response.StatusCode, body
			}
			if time.Now().After(end) {
				t.Fatal(err)
			}
		}
	}
	if code, _ := get("/readyz"); code != 200 {
		t.Fatalf("readyz = %d", code)
	}
	code, body := get("/v1/me")
	if notice, ok := sharedmaintenance.FromResponse(code, body); !ok || notice.Text != "Restoring." {
		t.Fatalf("answer = %d %s", code, body)
	}
	cancel()
	if err = <-ended; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if conn, err := net.Dial("tcp", address); err == nil {
		conn.Close()
		t.Fatal("the small server still listens")
	}
}
