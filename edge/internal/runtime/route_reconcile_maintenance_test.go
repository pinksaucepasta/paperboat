package runtime

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/node"
)

func TestRouteReconcileDuringMaintenanceIsNotLogged(t *testing.T) {
	var out bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	defer slog.SetDefault(previous)
	worker := &RouteWorker{State: node.New("edge_1")}
	worker.recordReconcile(context.Background(), control.ErrMaintenance)
	if strings.Contains(out.String(), "route_reconcile_failed") {
		t.Fatalf("maintenance was logged: %s", out.String())
	}
	worker.recordReconcile(context.Background(), errors.New("route snapshot rejected"))
	if !strings.Contains(out.String(), "route_reconcile_failed") {
		t.Fatal("a real failure was not logged")
	}
}
