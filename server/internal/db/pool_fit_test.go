package db

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// The configured pool sizes are kept when the server's limit cannot be read, and the log says so.
func TestAnUnknownConnectionLimitIsLogged(t *testing.T) {
	var logged bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	database, err := Open(config.Database{Driver: "postgres", DSN: "postgres://user:hidden@127.0.0.1:1/app?sslmode=disable"})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if out := logged.String(); !strings.Contains(out, "database_connection_limit_unknown") || strings.Contains(out, "hidden") {
		t.Fatalf("logged %q", out)
	}
}

func TestRolloutInstancesAlwaysFitMaxConnections(t *testing.T) {
	// A rollout plus a rollback can run RolloutInstances servers at their peak at once; none may exceed the server's limit.
	for usable := 16; usable <= 500; usable++ {
		request, direct := fitPoolSizes(20, 6, usable)
		if peak := RolloutInstances * int(request+direct+migrationConns); peak > usable {
			t.Fatalf("usable %d: pools %d+%d+%d on %d servers need %d", usable, request, direct, migrationConns, RolloutInstances, peak)
		}
		if request < 1 || direct < 1 {
			t.Fatalf("usable %d: pools %d+%d leave a pool empty", usable, request, direct)
		}
	}
	// prod: max_connections 100, 3 reserved. It used to need 4 x 26 = 104.
	if request, direct := fitPoolSizes(20, 6, 97); request != 16 || direct != 6 {
		t.Fatalf("prod sizes = %d+%d, want 16+6", request, direct)
	}
	// A roomy server keeps the configured sizes.
	if request, direct := fitPoolSizes(20, 6, 400); request != 20 || direct != 6 {
		t.Fatalf("roomy sizes = %d+%d, want 20+6", request, direct)
	}
}
