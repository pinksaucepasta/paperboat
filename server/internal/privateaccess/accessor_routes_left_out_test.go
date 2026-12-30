package privateaccess

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

type fakeAccessorRows []dbsqlc.ListPrivateAccessCarrierAdmissionsForEdgeV1Row

func (f fakeAccessorRows) ListPrivateAccessRoutesForMachineV1(context.Context, dbsqlc.ListPrivateAccessRoutesForMachineV1Params) ([]dbsqlc.ListPrivateAccessRoutesForMachineV1Row, error) {
	out := make([]dbsqlc.ListPrivateAccessRoutesForMachineV1Row, len(f))
	for i, row := range f {
		out[i] = dbsqlc.ListPrivateAccessRoutesForMachineV1Row(row)
	}
	return out, nil
}

func (f fakeAccessorRows) ListPrivateAccessCarrierAdmissionsForEdgeV1(context.Context, dbsqlc.ListPrivateAccessCarrierAdmissionsForEdgeV1Params) ([]dbsqlc.ListPrivateAccessCarrierAdmissionsForEdgeV1Row, error) {
	return f, nil
}

func TestInvalidPrivateAccessRowCostsOnlyItself(t *testing.T) {
	now := time.Now().UTC()
	row := func(tunnel, machine string) dbsqlc.ListPrivateAccessCarrierAdmissionsForEdgeV1Row {
		return dbsqlc.ListPrivateAccessCarrierAdmissionsForEdgeV1Row{
			AccountID: "account_1", ResourceKind: "tunnel", ResourceID: tunnel, TunnelName: "payments", RouteName: "default", ConnectorID: "connector_1",
			CarrierSessionID: "session_1", RouteID: "route_" + tunnel, RouteGeneration: 1, SessionGeneration: 1, ProcessGeneration: 1, ConfigGeneration: 1, AssignmentGeneration: 1,
			EdgeNodeID: "edge_1", EdgeProcessEpoch: "epoch_001", Protocol: "http", Hostname: "web.example.test", EdgeEndpoints: []string{"h2://edge.example.test:25001", "h3://edge.example.test:25002"},
			ExpiresAt: now.Add(time.Minute), TunnelID: "carrier_1", CarrierConnectorID: "connector_1", AssignmentID: "assignment_1", ConfigContentHash: "sha256:" + strings.Repeat("a", 64), MatchType: "exact",
			EdgeCarrierServerSpkiSha256: "sha256:" + strings.Repeat("b", 64), EdgeCarrierServerCertificateChainPem: "test-public-certificate-chain",
			AccessorMachineID: machine, InstallationGeneration: 1, AccessorPublicKey: sql.NullString{String: "ugS1P3D8QWeKLIzyLOMZD8l_wp1lo6uY6NdicTbDz58", Valid: true},
		}
	}
	for name, spoil := range map[string]func(*dbsqlc.ListPrivateAccessCarrierAdmissionsForEdgeV1Row){
		"expired":        func(r *dbsqlc.ListPrivateAccessCarrierAdmissionsForEdgeV1Row) { r.ExpiresAt = now },
		"malformed hash": func(r *dbsqlc.ListPrivateAccessCarrierAdmissionsForEdgeV1Row) { r.ConfigContentHash = "bad" },
		"no machine key": func(r *dbsqlc.ListPrivateAccessCarrierAdmissionsForEdgeV1Row) { r.AccessorPublicKey = sql.NullString{} },
	} {
		t.Run(name, func(t *testing.T) {
			bad, badToo := row("tunnel_bad", "machine_1"), row("tunnel_bad", "machine_2")
			spoil(&bad)
			spoil(&badToo)
			repository := &AccessorRepository{queries: fakeAccessorRows{row("tunnel_a", "machine_1"), bad, badToo, row("tunnel_b", "machine_1")}, now: func() time.Time { return now }}
			for list, read := range map[string]func() ([]AccessorAdmission, error){
				"machine": func() ([]AccessorAdmission, error) {
					return repository.MachineRoutes(t.Context(), "account_1", "machine_1")
				},
				"edge": func() ([]AccessorAdmission, error) {
					return repository.EdgeAdmissions(t.Context(), "edge_1", "epoch_001")
				},
			} {
				var logs bytes.Buffer
				previous := slog.Default()
				slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
				got, err := read()
				slog.SetDefault(previous)
				if err != nil || len(got) != 2 || got[0].ResourceID != "tunnel_a" || got[1].ResourceID != "tunnel_b" {
					t.Errorf("%s list = %+v, %v; want tunnel_a and tunnel_b", list, got, err)
				}
				if n := strings.Count(logs.String(), `"level":"ERROR"`); n != 1 || !strings.Contains(logs.String(), `"tunnel_id":"tunnel_bad"`) {
					t.Errorf("%s list recorded %d errors, want one that names tunnel_bad: %s", list, n, logs.String())
				}
			}
			// Nothing valid is an error, so the edge and the machines keep what they hold; no rows is an empty list.
			for _, rows := range []fakeAccessorRows{{bad, badToo}, {}} {
				repository.queries = rows
				routes, routesErr := repository.MachineRoutes(t.Context(), "account_1", "machine_1")
				admissions, admissionsErr := repository.EdgeAdmissions(t.Context(), "edge_1", "epoch_001")
				if failed := len(rows) != 0; (routesErr != nil) != failed || (admissionsErr != nil) != failed || len(routes)+len(admissions) != 0 {
					t.Errorf("%d rows, none valid: machine %v, %v; edge %v, %v", len(rows), routes, routesErr, admissions, admissionsErr)
				}
			}
		})
	}
}

// A tunnel past its end is in no list although the expiry worker has not marked it yet (test server, 2026-12-28 17:24 IST:
// both lists answered 503 for those seconds).
func TestExpiredPrivateTunnelLeavesTheOthersListedOnPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(t.Context(), database); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	f := newAccessorAcceptanceFixture(fmt.Sprint(time.Now().UnixNano()), now)
	other := newAccessorAcceptanceFixture("ending"+f.suffix, now) // its host and tunnel, in f's account and on f's edge
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = database.SQL().ExecContext(bg, `DELETE FROM paperboat.control_environments WHERE id IN (SELECT environment_id FROM paperboat.user_machines WHERE id IN ($1,$2))`, f.hostID, other.hostID)
		_, _ = database.SQL().ExecContext(bg, `DELETE FROM paperboat.users WHERE id IN ($1,$2)`, f.accountID, f.otherAccountID)
		_, _ = database.SQL().ExecContext(bg, `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, f.nodeID)
	})
	f.insert(t, database)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.SQL().ExecContext(t.Context(), query, args...); err != nil {
			t.Fatalf("%v: %s", err, query)
		}
	}
	exec(`INSERT INTO paperboat.user_machines (id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,public_identity_key,installation_generation) VALUES ($1,$2,$3,'linux','amd64','/workspace','online','occupied',true,$4,1)`, other.hostID, f.accountID, "env_"+other.hostID, other.hostPublicKey)
	testutil.LeasedTunnel{ID: other.leaseID, Host: "leased-" + other.suffix + ".tunnels.example.test", Account: f.accountID, Machine: other.hostID, Session: "owner_" + other.suffix, AccessMode: "private", Created: now, Expires: now.Add(time.Minute), Ready: true}.Insert(t, database.SQL())
	testutil.ServedLease{Suffix: other.suffix, Tunnel: other.leaseID, Account: f.accountID, Machine: other.hostID, Node: f.nodeID, Epoch: f.epoch, PublicKey: other.hostPublicKey, Now: now}.Serve(t, exec)

	repository, err := NewAccessorRepository(database)
	if err != nil {
		t.Fatal(err)
	}
	listed := func(at time.Time, tunnels ...string) {
		t.Helper()
		repository.now = func() time.Time { return at }
		var logs bytes.Buffer
		previous := slog.Default()
		slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
		defer slog.SetDefault(previous)
		routes, err := repository.MachineRoutes(t.Context(), f.accountID, f.accessorID)
		if err != nil {
			t.Errorf("machine routes: %v", err)
		}
		admissions, err := repository.EdgeAdmissions(t.Context(), f.nodeID, f.epoch)
		if err != nil {
			t.Errorf("edge admissions: %v", err)
		}
		// The queries leave an ended tunnel out; it is no invalid row.
		if strings.Contains(logs.String(), "left out") {
			t.Errorf("an ended tunnel was read as an invalid row: %s", logs.String())
		}
		for list, got := range map[string][]AccessorAdmission{"machine": routes, "edge": admissions} {
			found := map[string]bool{}
			for _, a := range got {
				found[a.ResourceID] = true
			}
			if len(found) != len(tunnels) {
				t.Errorf("%s list holds tunnels %v, want %v", list, found, tunnels)
			}
			for _, tunnel := range tunnels {
				if !found[tunnel] {
					t.Errorf("%s list misses tunnel %s", list, tunnel)
				}
			}
		}
	}
	listed(now, f.leaseID, other.leaseID)
	listed(now.Add(time.Minute), f.leaseID) // the moment it ends
	var state string
	if err := database.SQL().QueryRowContext(t.Context(), `SELECT desired_state FROM paperboat.tunnels WHERE id=$1`, other.leaseID).Scan(&state); err != nil || state != "active" {
		t.Fatalf("ended tunnel's state=%q, %v; want one not marked yet", state, err)
	}
}
