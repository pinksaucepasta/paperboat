package usermachines

import (
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/nativeprivateaccess"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

func TestSDKSessionPrivatePortAuthorization(t *testing.T) {
	f, _, signer := newWorkspaceDescriptorFixture(t)
	ctx, token, session := sdkSession(t, f, "private_access")
	services := machineservices.New(f.store, "local.example.test")
	now := time.Now().UTC()
	_, err := services.RecordMachineServices(ctx, "env_"+f.suffix, f.machine, wire.Snapshot{Schema: "paperboat.machine-services/v1", InstallationGeneration: 1, BootID: "sdk-boot-0123456789", StartedAt: now, Generation: 1, Services: []wire.Port{{Port: 5432, AddressFamily: "ipv4"}, {Port: 5433, AddressFamily: "ipv4"}}}, now)
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := nativeprivateaccess.NewSQLResolver(f.store)
	if err != nil {
		t.Fatal(err)
	}
	service := nativeprivateaccess.Service{Resolver: resolver, Signer: signer, Issuer: f.service.issuer}
	request := nativeprivateaccess.Request{AccountID: f.account, UserID: f.account, CLIClientSessionID: session, OperationID: "operation_sdk_private", ResourceKind: "machine_service", ResourceID: f.machine, RouteID: "tcp:5432", Protocol: "tcp"}
	grant, err := service.Issue(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := signer.VerifyCredential(grant.Credential, f.service.issuer, "native_private", time.Now())
	if err != nil || claims.CLIClientSessionID != session || claims.MachineID != f.machine || claims.RouteID != "tcp:5432" || claims.SourceMachineID != "" || claims.WorkspaceID != "personal" {
		t.Fatal("private grant lost exact session/port/workspace")
	}
	// The app behind the port learns the recipe's name, not its creator's; a person's own session names the person.
	if claims.TokenName == "" || claims.Email != "" || claims.Name != "" {
		t.Fatalf("a recipe connects as %q %q, token %q", claims.Email, claims.Name, claims.TokenName)
	}
	for _, tc := range []struct {
		name   string
		change func(*nativeprivateaccess.Request)
	}{
		{"other port", func(r *nativeprivateaccess.Request) { r.RouteID = "tcp:5433" }},
		{"other target", func(r *nativeprivateaccess.Request) { r.ResourceID = "foreign-machine" }},
		{"other peer", func(r *nativeprivateaccess.Request) { r.CLIClientSessionID = "foreign-session" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := request
			tc.change(&r)
			if g, e := service.Issue(ctx, r); e == nil || g.Credential != "" {
				t.Fatal("unauthorized private grant issued")
			}
		})
	}
	if _, err := f.store.SQL().ExecContext(ctx, `UPDATE paperboat.recipe_reach_rules SET action='exec' WHERE recipe_id=$1`, token); err != nil {
		t.Fatal(err)
	}
	if g, e := service.Issue(ctx, request); e == nil || g.Credential != "" {
		t.Fatal("exec-only token obtained private access")
	}
	// A service in the reach opens exactly the port it names on its machine, and nothing else there.
	name := "pn_reach_" + f.suffix
	if _, err := f.store.SQL().ExecContext(ctx, `INSERT INTO paperboat.machine_port_names(id,scope,owner_account_id,name,port,machine_id,created_by) VALUES($1,'machine',$3,'db',5432,$2,$3)`, name, f.machine, f.account); err != nil {
		t.Fatal(err)
	}
	for kind, target := range map[string]string{"service": name, "machine_services": f.machine, "all_services": ""} {
		if _, err := f.store.SQL().ExecContext(ctx, `UPDATE paperboat.recipe_reach_rules SET action='private_access',target_kind=$2,target_id=$3,ports='[1,65535]' WHERE recipe_id=$1`, token, kind, target); err != nil {
			t.Fatal(err)
		}
		for route, open := range map[string]bool{"tcp:5432": true, "tcp:5433": false} {
			r := request
			r.OperationID, r.RouteID = "operation_"+kind+route[4:], route
			if g, e := service.Issue(ctx, r); (e == nil && g.Credential != "") != open {
				t.Errorf("%s, %s: granted %v (%v), want %v", kind, route, e == nil, e, open)
			}
		}
		for _, no := range []struct {
			machine, capability string
			port                any
		}{{f.machine, "private_access", nil}, {f.machine, "exec", nil}, {f.machine, "exec", 5432}, {"foreign-machine", "private_access", 5432}} {
			var got bool
			if err := f.store.SQL().QueryRowContext(ctx, `SELECT paperboat.recipe_reach_allows($1,$2,$3,$4::integer)`, token, no.machine, no.capability, no.port).Scan(&got); err != nil || got {
				t.Errorf("%s: %s %v on %s = %v (%v)", kind, no.capability, no.port, no.machine, got, err)
			}
		}
	}
}
