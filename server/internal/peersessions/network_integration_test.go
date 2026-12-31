package peersessions

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
	wire "github.com/pinksaucepasta/paperboat/shared/peeridentity"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
	"github.com/pinksaucepasta/paperboat/shared/relaylimits"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/helperruntime"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/peeridentity"
	"github.com/pinksaucepasta/paperboat/server/internal/teaminbox"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
	"golang.org/x/crypto/curve25519"
)

func TestNetworkAuthorityProductionIdentityAndAccessLifecycle(t *testing.T) {
	holdBinary := os.Getenv("PAPERBOAT_TASK40_RUNTIME_HOLD_BIN")
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run peer network integration")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err = db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	suffix := strings.ToLower(strings.ReplaceAll(t.Name(), "/", "_")) + strconv.FormatInt(time.Now().UnixNano(), 10)
	userID, cliID, machineID, envID := "network_user_"+suffix, "network_cli_"+suffix, "network_machine_"+suffix, "network_env_"+suffix
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$2,$3,'active')`, userID, "workos_"+userID, userID+"@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,$3,'network test','desktop','test',ARRAY['machines:connect'],'active',$4,$4)`, cliID, userID, "client_"+suffix, now); err != nil {
		t.Fatal(err)
	}
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) VALUES($1,$2,$3)`, envID, "workspace_"+suffix, userID); err != nil {
		t.Fatal(err)
	}
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$3,'linux','amd64','/workspace','online','occupied',true,1)`, machineID, userID, envID); err != nil {
		t.Fatal(err)
	}

	identityRepo, err := peeridentity.NewSQLRepository(store, audit.NewWriter(store))
	if err != nil {
		t.Fatal(err)
	}
	identityService, err := peeridentity.NewService(identityRepo)
	if err != nil {
		t.Fatal(err)
	}
	rootPublic, rootPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rootFingerprint := sha256.Sum256(rootPublic)
	keyID, err := peeridentity.KeyID(rootPublic)
	if err != nil {
		t.Fatal(err)
	}
	cliTLSDER, cliTLSPrivate, cliQUICPublic := networkEndpointTLS(t, "cli", now)
	cliRaw, cliFingerprint := networkCertificateWithKeys(t, rootPrivate, userID, wire.RoleCLI, cliID, 1, 1, cliQUICPublic, now, now.Add(time.Hour))
	_, err = identityService.Bootstrap(ctx, peeridentity.BootstrapRequest{CLIClientSessionID: cliID, RootPublicKey: rootPublic, RegisterRequest: peeridentity.RegisterRequest{OperationID: "operation_bootstrap_" + suffix, UserID: userID, KeyID: keyID, Certificate: cliRaw, Expected: wire.Expected{AccountID: userID, Role: wire.RoleCLI, EndpointID: cliID, Generation: 1, Serial: 1}, ExpectedRootFingerprint: rootFingerprint, ExpectedCertificateFingerprint: cliFingerprint, ExpectedIssuedAt: now, ExpectedExpiresAt: now.Add(time.Hour), Now: now}})
	if err != nil {
		t.Fatal(err)
	}
	machineTLSDER, machineTLSPrivate, machineQUICPublic := networkEndpointTLS(t, "machine", now)
	request, err := identityService.RequestMachineEndpoint(ctx, peeridentity.MachineEndpointRequest{OperationID: "operation_machine_request_" + suffix, UserID: userID, EndpointID: machineID, Generation: 1, QUICPublicKey: machineQUICPublic, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	machineRaw, machineFingerprint := networkCertificateWithKeys(t, rootPrivate, userID, wire.RoleMachine, machineID, 1, 1, request.QUICPublicKey, now, now.Add(time.Hour))
	_, err = identityService.Register(ctx, peeridentity.RegisterRequest{OperationID: "operation_machine_certificate_" + suffix, UserID: userID, KeyID: keyID, Certificate: machineRaw, Expected: wire.Expected{AccountID: userID, Role: wire.RoleMachine, EndpointID: machineID, Generation: 1, Serial: 1}, ExpectedRootFingerprint: rootFingerprint, ExpectedCertificateFingerprint: machineFingerprint, ExpectedIssuedAt: now, ExpectedExpiresAt: now.Add(time.Hour), Now: now})
	if err != nil {
		t.Fatal(err)
	}

	signingPublic, signingPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := mint.New([]mint.Key{{ID: "network-test", PrivateKey: signingPrivate}}, "network-test", mint.MaxProofTTL)
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewNetworkService(store, provider, "https://api.example.test")
	if err != nil {
		t.Fatal(err)
	}
	usePolicyCache(t, service, store)
	service.now = func() time.Time { return now }
	cliPrivate, cliPublic := networkX25519Key(t)
	machinePrivate, machinePublic := networkX25519Key(t)
	cliDisco := networkDiscoPublic(t, cliPrivate)
	machineDisco := networkDiscoPublic(t, machinePrivate)
	cliRegistration, err := service.Register(ctx, NetworkRegistration{OperationID: "operation_network_cli_" + suffix, UserID: userID, EndpointID: cliID, Role: "cli", EndpointGeneration: 1, WireGuardPublicKey: cliPublic, DiscoPublicKey: cliDisco, QUICCertificateFingerprint: cliFingerprint[:]})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET seat_state='occupied' WHERE id=$1`, machineID); err != nil {
		t.Fatal(err)
	}
	machineRegistration, err := service.Register(ctx, NetworkRegistration{OperationID: "operation_network_machine_" + suffix, UserID: userID, EndpointID: machineID, Role: "machine", MachineID: machineID, EndpointGeneration: 1, MachineGeneration: 1, WireGuardPublicKey: machinePublic, DiscoPublicKey: machineDisco, QUICCertificateFingerprint: machineFingerprint[:]})
	if err != nil {
		t.Fatal(err)
	}
	if cliRegistration.VirtualAddress == machineRegistration.VirtualAddress {
		t.Fatal("allocator reused virtual address")
	}
	regionalNodeID := "regional_node_" + suffix
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,endpoint_host,endpoint_tcp_port,endpoint_quic_port,state,ready,last_heartbeat_at,node_generation,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,allowed_account_ids) VALUES($1,'task8','v1',$2,'relay.example.test',443,444,'ready',true,$3,1,'hel','hel-a',ARRAY['relay'],ARRAY['derp_quic'],20,$3,$4,ARRAY[$5])`, regionalNodeID, "epoch_"+suffix, now, now.Add(time.Minute), userID); err != nil {
		t.Fatal(err)
	}
	defer store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, regionalNodeID)
	// Every enrolled machine uses the same active seat authority. Refresh and
	// registration must deny a released machine consistently.
	if _, err = service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_client_config_" + suffix, UserID: userID, EndpointID: machineID}); err != nil {
		t.Fatalf("active machine configuration: %v", err)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET seat_state='released' WHERE id=$1`, machineID); err != nil {
		t.Fatal(err)
	}
	if _, err = service.Register(ctx, NetworkRegistration{OperationID: "operation_network_machine_" + suffix, UserID: userID, EndpointID: machineID, Role: "machine", MachineID: machineID, EndpointGeneration: 1, MachineGeneration: 1, WireGuardPublicKey: machinePublic, DiscoPublicKey: machineDisco, QUICCertificateFingerprint: machineFingerprint[:]}); !errors.Is(err, ErrDenied) {
		t.Fatalf("released machine registration: %v", err)
	}
	if _, err = service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_host_released_" + suffix, UserID: userID, EndpointID: machineID}); err == nil {
		t.Fatal("released machine received network configuration")
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET seat_state='occupied' WHERE id=$1`, machineID); err != nil {
		t.Fatal(err)
	}
	initialCLIPrivate := append([]byte(nil), cliPrivate...)
	initialCLIConfig, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_initial_config_" + suffix, UserID: userID, EndpointID: cliID})
	if err != nil {
		t.Fatal(err)
	}
	assertRegionalCandidates(t, initialCLIConfig.CandidateSet, userID, cliID, regionalNodeID, 1)
	assertNetworkConfig(t, initialCLIConfig.Configuration, cliID, machineID, "dial", 1)
	initialScopes := networkClaims(t, initialCLIConfig.Configuration)["peers"].([]any)[0].(map[string]any)["scopes"].([]any)
	initialScope := initialScopes[0].(map[string]any)
	if initialScope["resource_kind"] != "machine_network" || initialScope["capability"] != "connect" {
		t.Fatal("session-free configuration granted application access")
	}
	assertRelayGrant(t, initialCLIConfig.RelayGrants, userID, cliID, regionalNodeID, "epoch_"+suffix, 1, cliPublic, cliDisco, cliFingerprint, 1)
	// A Paperboat-managed node carries no hosting; the account's own pbh relay is self_hosted, which
	// is the only relay an Unlimited transfer may use.
	if hosting, ok := networkClaims(t, initialCLIConfig.CandidateSet)["nodes"].([]any)[0].(map[string]any)["hosting"]; ok {
		t.Fatalf("managed node hosting=%v", hosting)
	}
	installationKey := sha256.Sum256([]byte("hosting_" + suffix))
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) VALUES($1,$2,$3,$3,$4,'hosting test','relay','account',$5,$1,true)`, "install_hosting_"+suffix, regionalNodeID, installationKey[:], []byte{1}, userID); err != nil {
		t.Fatal(err)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.control_tunnel_nodes SET tls_spki_sha256=$2 WHERE id=$1`, regionalNodeID, installationKey[:]); err != nil {
		t.Fatal(err)
	}
	ownRelayConfig, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_own_relay_config_" + suffix, UserID: userID, EndpointID: cliID})
	if err != nil {
		t.Fatal(err)
	}
	assertRegionalCandidates(t, ownRelayConfig.CandidateSet, userID, cliID, regionalNodeID, 1)
	if hosting := networkClaims(t, ownRelayConfig.CandidateSet)["nodes"].([]any)[0].(map[string]any)["hosting"]; hosting != "self_hosted" {
		t.Fatalf("own relay hosting=%v", hosting)
	}
	if _, err = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.selfhost_installations WHERE id=$1`, "install_hosting_"+suffix); err != nil {
		t.Fatal(err)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.control_tunnel_nodes SET tls_spki_sha256=NULL WHERE id=$1`, regionalNodeID); err != nil {
		t.Fatal(err)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.control_tunnel_nodes SET state='draining',ready=false,drain_deadline=$2 WHERE id=$1`, regionalNodeID, now.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	drainingConfig, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_draining_config_" + suffix, UserID: userID, EndpointID: cliID})
	if err != nil {
		t.Fatal(err)
	}
	assertRegionalCandidates(t, drainingConfig.CandidateSet, userID, cliID, "", 0)
	if len(drainingConfig.RelayGrants) != 0 {
		t.Fatalf("draining relay grants=%d", len(drainingConfig.RelayGrants))
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.control_tunnel_nodes SET state='ready',ready=true,drain_deadline=NULL WHERE id=$1`, regionalNodeID); err != nil {
		t.Fatal(err)
	}
	rotatedPrivate, rotatedPublic := networkX25519Key(t)
	rotatedDisco := networkDiscoPublic(t, rotatedPrivate)
	if _, err = service.Register(ctx, NetworkRegistration{OperationID: "operation_network_cli_" + suffix, UserID: userID, EndpointID: cliID, Role: "cli", EndpointGeneration: 1, WireGuardPublicKey: cliPublic, DiscoPublicKey: rotatedDisco, QUICCertificateFingerprint: cliFingerprint[:]}); !errors.Is(err, ErrConflict) {
		t.Fatalf("registration replay changed disco=%v", err)
	}
	rotated, err := service.Register(ctx, NetworkRegistration{OperationID: "operation_network_rotate_" + suffix, UserID: userID, EndpointID: cliID, Role: "cli", EndpointGeneration: 1, ExpectedKeyGeneration: 1, WireGuardPublicKey: rotatedPublic, DiscoPublicKey: rotatedDisco, QUICCertificateFingerprint: cliFingerprint[:]})
	if err != nil {
		t.Fatal(err)
	}
	if rotated.KeyGeneration != 2 || rotated.VirtualAddress != cliRegistration.VirtualAddress {
		t.Fatalf("rotation=%+v initial=%+v", rotated, cliRegistration)
	}
	cliPrivate, cliPublic = rotatedPrivate, rotatedPublic
	cliDisco = rotatedDisco
	if _, err = service.Register(ctx, NetworkRegistration{OperationID: "operation_network_wrong_role_" + suffix, UserID: userID, EndpointID: cliID, Role: "machine", MachineID: cliID, EndpointGeneration: 1, MachineGeneration: 1, WireGuardPublicKey: machinePublic, DiscoPublicKey: machineDisco, QUICCertificateFingerprint: cliFingerprint[:]}); !errors.Is(err, ErrDenied) {
		t.Fatalf("wrong role=%v", err)
	}
	if _, err = service.Register(ctx, NetworkRegistration{OperationID: "operation_network_wrong_key_" + suffix, UserID: userID, EndpointID: cliID, Role: "cli", EndpointGeneration: 1, ExpectedKeyGeneration: 2, WireGuardPublicKey: machinePublic, DiscoPublicKey: machineDisco, QUICCertificateFingerprint: machineFingerprint[:]}); !errors.Is(err, ErrDenied) {
		t.Fatalf("wrong certificate key=%v", err)
	}
	if _, err = service.Register(ctx, NetworkRegistration{OperationID: "operation_network_cross_account_" + suffix, UserID: "foreign_" + suffix, EndpointID: cliID, Role: "cli", EndpointGeneration: 1, WireGuardPublicKey: machinePublic, DiscoPublicKey: machineDisco, QUICCertificateFingerprint: cliFingerprint[:]}); !errors.Is(err, ErrDenied) {
		t.Fatalf("cross account=%v", err)
	}

	accessID := "umas_network_" + suffix
	grantExpiry := now.Add(4 * time.Minute)
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,helper_terminal_session_id,helper_file_session_id,capabilities,operation_id,expires_at) VALUES('control_plane_signed',$1,$2,$3,$4,$5,'https://machine.example.test',$6,$7,ARRAY['terminal','files','private_access'],$8,$9)`, accessID, machineID, userID, envID, cliID, "jti_terminal_"+suffix, "jti_file_"+suffix, "operation_access_"+suffix, grantExpiry); err != nil {
		t.Fatal(err)
	}
	cliConfig, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_config_cli_" + suffix, UserID: userID, EndpointID: cliID})
	if err != nil {
		t.Fatal(err)
	}
	// The mesh pairs the CLI and its machine: one account network membership, the session rights stay out.
	assertRelayGrant(t, cliConfig.RelayGrants, userID, cliID, regionalNodeID, "epoch_"+suffix, 1, cliPublic, cliDisco, cliFingerprint, 1)
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.peer_network_identities SET disco_public_key=NULL WHERE user_id=$1 AND endpoint_id=$2`, userID, machineID); err != nil {
		t.Fatal(err)
	}
	derpOnly, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_config_derp_only_" + suffix, UserID: userID, EndpointID: cliID})
	if err != nil {
		t.Fatal(err)
	}
	derpClaims := networkClaims(t, derpOnly.RelayGrants[0])
	if _, ok := derpClaims["peer_relay"]; ok {
		t.Fatalf("legacy identity received peer-relay authority=%v", derpClaims)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.peer_network_identities SET disco_public_key=$1 WHERE user_id=$2 AND endpoint_id=$3`, machineDisco, userID, machineID); err != nil {
		t.Fatal(err)
	}
	machineConfig, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_config_machine_" + suffix, UserID: userID, EndpointID: machineID})
	if err != nil {
		t.Fatal(err)
	}
	runtimeRelayClaims := networkClaims(t, machineConfig.RelayGrants[0])
	// Relay control follows the account network membership (derpquic networkMember), not a key list.
	if members, _ := runtimeRelayClaims["memberships"].([]any); len(members) != 1 || members[0].(map[string]any)["resource_id"] != peernetwork.AccountNetworkID(userID) || runtimeRelayClaims["relay_control_peers"] != nil {
		t.Fatalf("machine relay memberships=%v control=%v", runtimeRelayClaims["memberships"], runtimeRelayClaims["relay_control_peers"])
	}
	assertNetworkConfig(t, cliConfig.Configuration, cliID, machineID, "dial", 4)
	assertNetworkConfig(t, machineConfig.Configuration, machineID, cliID, "accept", 4)

	// A teammate keeps an independently rooted CLI identity. The signed network
	// projection joins that identity to the enrolled owner's exact machine key;
	// it never copies either account's private identity material.
	sharedUser, sharedCLI, teamID := "network_shared_user_"+suffix, "network_shared_cli_"+suffix, "nt-"+suffix[len(suffix)-24:]
	// A teammate reaches a shared machine only through an explicit team workspace.
	sharedScope := workspace.WithContext(ctx, workspace.Scope{ID: teamID, TeamID: teamID})
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$2,$3,'active')`, sharedUser, "workos_"+sharedUser, sharedUser+"@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,$3,'shared network test','desktop','test',ARRAY['machines:connect'],'active',$4,$4)`, sharedCLI, sharedUser, "client_shared_"+suffix, now); err != nil {
		t.Fatal(err)
	}
	sharedRootPublic, sharedRootPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sharedRootFingerprint := sha256.Sum256(sharedRootPublic)
	sharedKeyID, _ := peeridentity.KeyID(sharedRootPublic)
	sharedTLSDER, sharedTLSPrivate, sharedQUICPublic := networkEndpointTLS(t, "shared", now)
	sharedRaw, sharedFingerprint := networkCertificateWithKeys(t, sharedRootPrivate, sharedUser, wire.RoleCLI, sharedCLI, 1, 1, sharedQUICPublic, now, now.Add(time.Hour))
	if _, err = identityService.Bootstrap(ctx, peeridentity.BootstrapRequest{CLIClientSessionID: sharedCLI, RootPublicKey: sharedRootPublic, RegisterRequest: peeridentity.RegisterRequest{OperationID: "operation_shared_bootstrap_" + suffix, UserID: sharedUser, KeyID: sharedKeyID, Certificate: sharedRaw, Expected: wire.Expected{AccountID: sharedUser, Role: wire.RoleCLI, EndpointID: sharedCLI, Generation: 1, Serial: 1}, ExpectedRootFingerprint: sharedRootFingerprint, ExpectedCertificateFingerprint: sharedFingerprint, ExpectedIssuedAt: now, ExpectedExpiresAt: now.Add(time.Hour), Now: now}}); err != nil {
		t.Fatal(err)
	}
	sharedPrivate, sharedPublic := networkX25519Key(t)
	sharedDisco := networkDiscoPublic(t, sharedPrivate)
	if _, err = service.Register(ctx, NetworkRegistration{OperationID: "operation_shared_network_" + suffix, UserID: sharedUser, EndpointID: sharedCLI, Role: "cli", EndpointGeneration: 1, WireGuardPublicKey: sharedPublic, DiscoPublicKey: sharedDisco, QUICCertificateFingerprint: sharedFingerprint[:]}); err != nil {
		t.Fatal(err)
	}
	// Exact runtime-carrier readiness is required independently of the native
	// network identity. Bind the enrolled machine's current worker and public key
	// to a fresh, eligible edge attachment before requesting operation grants.
	runtimeIdentity := base64.RawURLEncoding.EncodeToString(machineQUICPublic[:])
	runtimeRouteID := "network_route_" + suffix
	runtimeEdgeID, runtimeEdgeEpoch := "network_edge_"+suffix, "network_edge_epoch_"+suffix
	defer func() {
		if _, cleanupErr := store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.runtime_carrier_attachments WHERE route_id=$1`, runtimeRouteID); cleanupErr != nil {
			t.Errorf("cleanup runtime carrier: %v", cleanupErr)
		}
		if _, cleanupErr := store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, runtimeEdgeID); cleanupErr != nil {
			t.Errorf("cleanup runtime edge: %v", cleanupErr)
		}
	}()
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, []any{teamID, userID}},
		{`INSERT INTO paperboat.billing_workspaces(id,team_id,state,period_start,period_end) VALUES($1,$2,'active',now()-interval '1 hour',now()+interval '1 hour')`, []any{"network_billing_" + suffix, teamID}},
		{`UPDATE paperboat.teams SET generation=1 WHERE team_id=$1`, []any{teamID}},
		{`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, []any{teamID, userID}},
		{`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, []any{teamID, sharedUser}},
		{`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, []any{teamID, machineID, userID}},
		{`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$3,'linux','amd64','/source','online','occupied',true,1)`, []any{"network_shared_source_" + suffix, sharedUser, "network_shared_source_env_" + suffix}},
		{`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$3,'linux','amd64','/owner-source','online','occupied',true,1)`, []any{"network_owner_source_" + suffix, userID, "network_owner_source_env_" + suffix}},
		{`UPDATE paperboat.user_machines SET observed_capabilities=configured_capabilities,worker_generation=1,public_identity_key=$2 WHERE id=$1`, []any{machineID, runtimeIdentity}},
		{`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,endpoint_host,endpoint_tcp_port,endpoint_quic_port,state,ready,last_heartbeat_at,node_generation,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,allowed_account_ids) VALUES($1,'task8','v1',$2,'edge.example.test',443,444,'ready',true,now(),1,'hel','hel-edge',ARRAY['edge'],ARRAY['http2','http3'],0,now(),now()+interval '1 hour',ARRAY[$3])`, []any{runtimeEdgeID, runtimeEdgeEpoch, userID}},
		{`INSERT INTO paperboat.control_helpers(id,environment_id,state) VALUES($1,$2,'active')`, []any{"network_helper_" + suffix, envID}},
		{`INSERT INTO paperboat.control_connector_generations(environment_id,machine_id,generation,edge_pool,edge_node_id,state) VALUES($1,$2,1,'task8',$3,'admitted')`, []any{envID, machineID, runtimeEdgeID}},
		{`INSERT INTO paperboat.control_routes(id,environment_id,kind,public_host,target_host,target_port,desired_revision,applied_revision,applied_node_id,applied_generation) VALUES($1,$2,'runtime_https_wss',$3,'127.0.0.1',8080,1,1,$4,1)`, []any{"network_route_" + suffix, envID, "network-" + suffix + ".example.test", runtimeEdgeID}},
		{`INSERT INTO paperboat.runtime_carrier_attachments(route_id,machine_id,account_id,installation_generation,worker_generation,process_id,generation,edge_node_id,edge_process_epoch,public_identity_key,route_revision,session_id,lease_session_id,admission,expires_at,ready,observed_at,active) VALUES($1,$2,$3,1,1,$4,1,$5,$6,$7,1,$8,$8,'{}',now()+interval '1 hour',true,now(),true)`, []any{runtimeRouteID, machineID, userID, "network_process_" + suffix, runtimeEdgeID, runtimeEdgeEpoch, runtimeIdentity, "session_" + uuid.NewString()}},
	} {
		if _, err = store.SQL().ExecContext(ctx, statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	teamstest.SetMachineAccess(t, store, teamID, machineID, sharedUser, "terminal", "exec", "managed_ssh", "files")
	// Keep only this fixture's live carrier observations fresh while the test
	// exercises descriptors and revocation; never change its authority or grants.
	refreshRuntimeCarrier := func() {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now() WHERE id=$1`, runtimeEdgeID); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.control_tunnel_nodes SET carriers_reported_at=now() WHERE id IN (SELECT edge_node_id FROM paperboat.runtime_carrier_attachments WHERE route_id=$1)`, runtimeRouteID); err != nil {
			t.Fatal(err)
		}
	}
	if route, err := store.Queries().GetActiveHelperRouteForEnvironment(ctx, envID); err != nil || route.ID != runtimeRouteID {
		t.Fatalf("runtime carrier fixture is not ready: route=%s err=%v", route.ID, err)
	}
	machineService := usermachines.New(store, audit.NewWriter(store), usermachines.Policy{}, nil)
	machineService.ConfigureMachineControl(nil, "https://api.example.test")
	machineService.ConfigureTerminalSessions(provider, nil)
	machineService.ConfigureFileTransfer(terminalprotocol.FileTransferPolicy{Revision: "shared-native-v1", MaxBatchFiles: 2, AutomaticMaxBatchBytes: 2 << 20, MaxConcurrentTransfers: 2, RetentionSeconds: 60, DeliveryTimeoutSeconds: 60, MaxPendingSpoolBytes: 2 << 20})
	execOperationID := "operation_shared_exec_" + suffix
	refreshRuntimeCarrier()
	hostPeerNetwork := func() (generation int64) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT (coalesce((SELECT generation FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='peer_network'),0)+coalesce((SELECT generation FROM paperboat.account_topic_generations WHERE account_id=(SELECT user_id FROM paperboat.user_machines WHERE id=$1) AND topic='peer_network'),0))`, machineID).Scan(&generation); err != nil {
			t.Fatal(err)
		}
		return generation
	}
	execHostBefore := hostPeerNetwork()
	execDescriptor, err := machineService.ExecDescriptor(sharedScope, sharedUser, "network_shared_source_"+suffix, machineID, sharedCLI, execOperationID)
	if err != nil {
		t.Fatal(err)
	}
	// Team access from another account is new to the host's peer network: it must refresh now,
	// not on its timer, or it drops the member's handshake (F18-02 on device).
	if execHostAfter := hostPeerNetwork(); execHostAfter <= execHostBefore {
		t.Fatalf("team exec access session left the host's peer_network generation at %d->%d; the host must be woken", execHostBefore, execHostAfter)
	}
	sharedAccess := execDescriptor.Auth.AccessSessionID
	if sharedAccess == "" || execDescriptor.Auth.Token == "" {
		t.Fatalf("shared exec descriptor=%#v", execDescriptor)
	}
	refreshRuntimeCarrier()
	ownerExecDescriptor, err := machineService.ExecDescriptor(ctx, userID, "network_owner_source_"+suffix, machineID, cliID, "operation_owner_exec_"+suffix)
	if err != nil {
		t.Fatal(err)
	}
	refreshRuntimeCarrier()
	activeExecDescriptor, err := machineService.ExecDescriptor(sharedScope, sharedUser, "network_shared_source_"+suffix, machineID, sharedCLI, "operation_shared_active_exec_"+suffix)
	if err != nil {
		t.Fatal(err)
	}
	refreshRuntimeCarrier()
	afterDisableExecDescriptor, err := machineService.ExecDescriptor(sharedScope, sharedUser, "network_shared_source_"+suffix, machineID, sharedCLI, "operation_shared_after_disable_exec_"+suffix)
	if err != nil {
		t.Fatal(err)
	}
	sharedTerminalID := "umts_network_shared_" + suffix
	if _, err = store.Queries().CreateUserMachineTerminalSession(ctx, dbsqlc.CreateUserMachineTerminalSessionParams{ID: sharedTerminalID, UserMachineID: machineID, OwnerAccount: sharedUser, OwnerTeamID: sql.NullString{String: teamID, Valid: true}, Name: "shared-shell"}); err != nil {
		t.Fatal(err)
	}
	refreshRuntimeCarrier()
	terminalDescriptor, err := machineService.ConnectTerminalSession(sharedScope, sharedUser, "network_shared_source_"+suffix, machineID, sharedCLI, sharedTerminalID)
	if err != nil || !terminalDescriptor.Connectable {
		t.Fatalf("shared terminal connectable=%v status=%q reason=%q err=%v", terminalDescriptor.Connectable, terminalDescriptor.Status, terminalDescriptor.Reason, err)
	}
	ownerSharedTerminalID := "umts_network_owner_shared_" + suffix
	if _, err = store.Queries().CreateUserMachineTerminalSession(ctx, dbsqlc.CreateUserMachineTerminalSessionParams{ID: ownerSharedTerminalID, UserMachineID: machineID, OwnerAccount: userID, OwnerTeamID: sql.NullString{String: teamID, Valid: true}, Name: "owner-shared-shell"}); err != nil {
		t.Fatal(err)
	}
	refreshRuntimeCarrier()
	ownerSharedTerminalDescriptor, err := machineService.ConnectTerminalSession(ctx, userID, "network_owner_source_"+suffix, machineID, cliID, ownerSharedTerminalID)
	if err != nil || !ownerSharedTerminalDescriptor.Connectable {
		t.Fatalf("owner shared terminal connectable=%v status=%q reason=%q err=%v", ownerSharedTerminalDescriptor.Connectable, ownerSharedTerminalDescriptor.Status, ownerSharedTerminalDescriptor.Reason, err)
	}
	var heldRuntime helperruntime.Client
	var heldRoute, heldOwnerToken string
	if holdBinary != "" {
		listenAddress := os.Getenv("PAPERBOAT_NETWORK_RUNTIME_LISTEN")
		if listenAddress == "" {
			listenAddress = "127.0.0.1:0"
		}
		holdDir := t.TempDir()
		holdInput := filepath.Join(holdDir, "runtime.json")
		ownerAuth := ownerSharedTerminalDescriptor.Terminal.Auth
		holdDocument, _ := json.Marshal(map[string]any{"issuer": "https://api.example.test", "key_id": "network-test", "public_key": base64.RawURLEncoding.EncodeToString(signingPublic), "owner_token": ownerAuth.Token, "environment_id": envID, "machine_id": machineID, "session_id": ownerSharedTerminalID, "account_id": userID, "listen_address": listenAddress})
		if err = os.WriteFile(holdInput, holdDocument, 0o600); err != nil {
			t.Fatal(err)
		}
		hold := exec.Command(holdBinary, "-test.run", "^TestTask40HoldBrowserRuntime$", "-test.timeout", "5m")
		hold.Env = append(os.Environ(), "PAPERBOAT_TASK40_BROWSER_RUNTIME="+holdInput)
		if err = hold.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = os.WriteFile(filepath.Join(holdDir, "runtime-stop"), []byte("stop"), 0o600)
			_ = hold.Wait()
		}()
		readyPath := filepath.Join(holdDir, "runtime-ready.json")
		var ready struct {
			PublicHost string `json:"public_host"`
			CertPEM    string `json:"cert_pem"`
		}
		deadline := time.Now().Add(15 * time.Second)
		for {
			readyBytes, readErr := os.ReadFile(readyPath)
			if readErr == nil && json.Unmarshal(readyBytes, &ready) == nil && ready.PublicHost != "" && ready.CertPEM != "" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("real terminal runtime fixture did not become ready")
			}
			time.Sleep(20 * time.Millisecond)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM([]byte(ready.CertPEM)) {
			t.Fatal("runtime fixture certificate is invalid")
		}
		if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.control_routes SET public_host=$2 WHERE id=$1`, "network_route_"+suffix, ready.PublicHost); err != nil {
			t.Fatal(err)
		}
		heldRuntime = helperruntime.Client{HTTPClient: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots}}, Timeout: 10 * time.Second}}
		heldRoute, heldOwnerToken = "https://"+ready.PublicHost, ownerAuth.Token
		machineService.ConfigureTerminalSessions(provider, heldRuntime.HTTPClient)
	}
	terminalOwnerConfig, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_terminal_owner_config_" + suffix, UserID: userID, EndpointID: cliID})
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("PAPERBOAT_TERMINAL_SHARING_FIXTURE") != "" {
		teamstest.SetMachineAccess(t, store, teamID, machineID, sharedUser)
	}
	if holdBinary == "" {
		// Without the held runtime process, a stub speaks the helper runtime frame protocol for the
		// one thing sharing reads from it: the owner's live terminal snapshot and its generation.
		stubHost, stubClient := terminalSnapshotRuntime(t, ownerSharedTerminalID)
		if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.control_routes SET public_host=$2,managed_public_host=$2 WHERE id=$1`, "network_route_"+suffix, stubHost); err != nil {
			t.Fatal(err)
		}
		machineService.ConfigureTerminalSessions(provider, stubClient)
	}
	sharingTeam, err := teams.NewService(store).Get(ctx, userID, teamID)
	if err != nil {
		t.Fatal(err)
	}
	viewerTeam, err := machineService.GrantTerminalSessionSharing(ctx, userID, teamID, ownerSharedTerminalID, teams.TerminalSessionGrantRequest{OperationID: "operation_terminal_view_" + suffix, ExpectedGeneration: sharingTeam.Generation, Audience: "selected_member", AccountID: sharedUser, Role: "viewer", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	peerNetworkGenerations := func() (host, source int64) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT (coalesce((SELECT generation FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='peer_network'),0)+coalesce((SELECT generation FROM paperboat.account_topic_generations WHERE account_id=(SELECT user_id FROM paperboat.user_machines WHERE id=$1) AND topic='peer_network'),0)),(coalesce((SELECT generation FROM paperboat.machine_topic_generations WHERE machine_id=$2 AND topic='peer_network'),0)+coalesce((SELECT generation FROM paperboat.account_topic_generations WHERE account_id=(SELECT user_id FROM paperboat.user_machines WHERE id=$2) AND topic='peer_network'),0))`, machineID, "network_shared_source_"+suffix).Scan(&host, &source); err != nil {
			t.Fatal(err)
		}
		return host, source
	}
	hostBefore, sourceBefore := peerNetworkGenerations()
	viewerTerminalDescriptor, err := machineService.ConnectSharedTerminalSession(ctx, sharedUser, "network_shared_source_"+suffix, sharedCLI, ownerSharedTerminalID)
	if err != nil || !viewerTerminalDescriptor.Connectable {
		t.Fatalf("viewer terminal connectable=%v status=%q reason=%q err=%v", viewerTerminalDescriptor.Connectable, viewerTerminalDescriptor.Status, viewerTerminalDescriptor.Reason, err)
	}
	// A cross-account join is new to both endpoints' peer networks: both must refresh at once, not on their timer.
	if hostAfter, sourceAfter := peerNetworkGenerations(); hostAfter <= hostBefore || sourceAfter <= sourceBefore {
		t.Fatalf("shared terminal join peer_network generations host %d->%d source %d->%d; both endpoints must be woken", hostBefore, hostAfter, sourceBefore, sourceAfter)
	}
	if viewerTerminalDescriptor.MachineGeneration < 1 {
		t.Fatalf("shared terminal descriptor machine_generation = %d; the CLI refuses a shared descriptor without one", viewerTerminalDescriptor.MachineGeneration)
	}
	viewerAccessID := viewerTerminalDescriptor.Terminal.Auth.AccessSessionID
	var viewerJTI string
	if err = store.SQL().QueryRowContext(ctx, `SELECT helper_terminal_session_id FROM paperboat.user_machine_access_sessions WHERE id=$1`, viewerAccessID).Scan(&viewerJTI); err != nil {
		t.Fatal(err)
	}
	terminalViewerConfig, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_terminal_viewer_config_" + suffix, UserID: sharedUser, EndpointID: sharedCLI})
	if err != nil {
		t.Fatal(err)
	}
	setTeamPeriodWithoutFence := func(end string) {
		t.Helper()
		tx, beginErr := store.SQL().BeginTx(ctx, nil)
		if beginErr != nil {
			t.Fatal(beginErr)
		}
		defer tx.Rollback()
		_, updateErr := tx.ExecContext(ctx, `ALTER TABLE paperboat.billing_workspaces DISABLE TRIGGER billing_workspace_team_entitlement`)
		if updateErr == nil {
			_, updateErr = tx.ExecContext(ctx, `UPDATE paperboat.billing_workspaces SET period_end=`+end+` WHERE team_id=$1`, teamID)
		}
		if _, enableErr := tx.ExecContext(ctx, `ALTER TABLE paperboat.billing_workspaces ENABLE TRIGGER billing_workspace_team_entitlement`); updateErr == nil {
			updateErr = enableErr
		}
		if updateErr == nil {
			updateErr = tx.Commit()
		}
		if updateErr != nil {
			t.Fatal(updateErr)
		}
	}
	setTeamPeriodWithoutFence(`now()-interval '1 second'`)
	expiredTerminalConfig, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_terminal_expired_config_" + suffix, UserID: sharedUser, EndpointID: sharedCLI})
	if err != nil {
		t.Fatal(err)
	}
	assertNoNetworkScope(t, expiredTerminalConfig.Configuration, "machine_access", viewerAccessID, "terminal")
	setTeamPeriodWithoutFence(`now()+interval '1 hour'`)
	terminalViewerMachineConfig, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_terminal_viewer_machine_config_" + suffix, UserID: userID, EndpointID: machineID})
	if err != nil {
		t.Fatal(err)
	}
	interactiveTeam, err := machineService.GrantTerminalSessionSharing(ctx, userID, teamID, ownerSharedTerminalID, teams.TerminalSessionGrantRequest{OperationID: "operation_terminal_control_" + suffix, ExpectedGeneration: viewerTeam.Sharing.Generation, Audience: "selected_member", AccountID: sharedUser, Role: "interactive", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	interactiveTerminalDescriptor, err := machineService.ConnectSharedTerminalSession(ctx, sharedUser, "network_shared_source_"+suffix, sharedCLI, ownerSharedTerminalID)
	if err != nil || !interactiveTerminalDescriptor.Connectable {
		t.Fatalf("interactive terminal connectable=%v status=%q reason=%q err=%v", interactiveTerminalDescriptor.Connectable, interactiveTerminalDescriptor.Status, interactiveTerminalDescriptor.Reason, err)
	}
	terminalInteractiveConfig, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_terminal_interactive_config_" + suffix, UserID: sharedUser, EndpointID: sharedCLI})
	if err != nil {
		t.Fatal(err)
	}
	terminalInteractiveMachineConfig, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_terminal_interactive_machine_config_" + suffix, UserID: userID, EndpointID: machineID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = machineService.RemoveTerminalParticipant(ctx, userID, ownerSharedTerminalID, sharedUser, "operation_terminal_remove_"+suffix, interactiveTeam.Sharing.Generation); err != nil {
		t.Fatal(err)
	}
	terminalRevokedConfig, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_terminal_revoked_config_" + suffix, UserID: sharedUser, EndpointID: sharedCLI})
	if err != nil {
		t.Fatal(err)
	}
	if path := os.Getenv("PAPERBOAT_TERMINAL_SHARING_FIXTURE"); path != "" {
		fixture := map[string]any{
			"issuer": "https://api.example.test", "signing_key_id": "network-test", "signing_public_key": base64.RawURLEncoding.EncodeToString(signingPublic),
			"cli": networkFixtureBinding(t, cliConfig.Configuration), "shared_cli": networkFixtureBinding(t, terminalViewerConfig.Configuration), "machine": networkFixtureBinding(t, terminalViewerMachineConfig.Configuration),
			"cli_private_key": base64.RawURLEncoding.EncodeToString(cliPrivate), "shared_cli_private_key": base64.RawURLEncoding.EncodeToString(sharedPrivate), "machine_private_key": base64.RawURLEncoding.EncodeToString(machinePrivate),
			"owner_shared_configuration": terminalOwnerConfig.Configuration, "terminal_viewer_configuration": terminalViewerConfig.Configuration, "terminal_viewer_machine_configuration": terminalViewerMachineConfig.Configuration,
			"terminal_interactive_configuration": terminalInteractiveConfig.Configuration, "terminal_interactive_machine_configuration": terminalInteractiveMachineConfig.Configuration, "terminal_revoked_configuration": terminalRevokedConfig.Configuration,
			"terminal_owner_descriptor": ownerSharedTerminalDescriptor, "terminal_viewer_descriptor": viewerTerminalDescriptor, "terminal_interactive_descriptor": interactiveTerminalDescriptor, "terminal_viewer_jti": viewerJTI,
			"exec_descriptor": execDescriptor, "owner_exec_descriptor": ownerExecDescriptor, "environment_id": envID, "helper_id": "network_helper_" + suffix,
			"owner_cli_tls_der": base64.RawURLEncoding.EncodeToString(cliTLSDER), "owner_cli_tls_private": base64.RawURLEncoding.EncodeToString(cliTLSPrivate),
			"shared_cli_tls_der": base64.RawURLEncoding.EncodeToString(sharedTLSDER), "shared_cli_tls_private": base64.RawURLEncoding.EncodeToString(sharedTLSPrivate),
			"machine_tls_der": base64.RawURLEncoding.EncodeToString(machineTLSDER), "machine_tls_private": base64.RawURLEncoding.EncodeToString(machineTLSPrivate),
		}
		encoded, encodeErr := json.Marshal(fixture)
		if encodeErr != nil {
			t.Fatal(encodeErr)
		}
		if writeErr := os.WriteFile(path, encoded, 0o600); writeErr != nil {
			t.Fatal(writeErr)
		}
		active, grantErr := machineService.TerminalSessionSharing(ctx, userID, ownerSharedTerminalID)
		if grantErr != nil {
			t.Fatal(grantErr)
		}
		active, grantErr = machineService.GrantTerminalSessionSharing(ctx, userID, teamID, ownerSharedTerminalID, teams.TerminalSessionGrantRequest{OperationID: "operation_terminal_restart_old_grant_" + suffix, ExpectedGeneration: active.Sharing.Generation, Audience: "selected_member", AccountID: sharedUser, Role: "viewer", Active: true})
		if grantErr != nil {
			t.Fatal(grantErr)
		}
		if _, closeErr := heldRuntime.Terminal(ctx, heldRoute, heldOwnerToken, "close", ownerSharedTerminalID, "operation_t40_close"); closeErr != nil {
			t.Fatal(closeErr)
		}
		restarted, restartErr := heldRuntime.Terminal(ctx, heldRoute, heldOwnerToken, "restart", ownerSharedTerminalID, "operation_t40_restart")
		if restartErr != nil || restarted.Generation != 2 {
			t.Fatalf("runtime restart generation=%d err=%v", restarted.Generation, restartErr)
		}
		// The host reports the restarted process in its runtime observation; that ends the old share.
		if _, reportErr := machineService.RecordTerminalStates(ctx, envID, machineID, false, []usermachines.TerminalStateObservation{{ID: ownerSharedTerminalID, State: "running", Generation: restarted.Generation}}); reportErr != nil {
			t.Fatal(reportErr)
		}
		if stale, staleErr := machineService.ConnectSharedTerminalSession(ctx, sharedUser, "network_shared_source_"+suffix, sharedCLI, ownerSharedTerminalID); !errors.Is(staleErr, usermachines.ErrTerminalSessionNotFound) || stale.Connectable {
			t.Fatalf("stale generation connectable=%v status=%q reason=%q expected terminal-session-not-found=%v", stale.Connectable, stale.Status, stale.Reason, errors.Is(staleErr, usermachines.ErrTerminalSessionNotFound))
		}
		current, currentErr := machineService.TerminalSessionSharing(ctx, userID, ownerSharedTerminalID)
		if currentErr != nil {
			t.Fatal(currentErr)
		}
		if current.Sharing.Audience != "none" {
			t.Fatalf("sharing audience after restart=%q", current.Sharing.Audience)
		}
		freshTeam, teamErr := teams.NewService(store).Get(ctx, userID, teamID)
		if teamErr != nil {
			t.Fatal(teamErr)
		}
		if _, grantErr = machineService.GrantTerminalSessionSharing(ctx, userID, teamID, ownerSharedTerminalID, teams.TerminalSessionGrantRequest{OperationID: "operation_terminal_restart_fresh_grant_" + suffix, ExpectedGeneration: freshTeam.Generation, Audience: "selected_member", AccountID: sharedUser, Role: "viewer", Active: true}); grantErr != nil {
			t.Fatal(grantErr)
		}
		fresh, freshErr := machineService.ConnectSharedTerminalSession(ctx, sharedUser, "network_shared_source_"+suffix, sharedCLI, ownerSharedTerminalID)
		if freshErr != nil || !fresh.Connectable {
			t.Fatalf("fresh generation connectable=%v status=%q reason=%q err=%v", fresh.Connectable, fresh.Status, fresh.Reason, freshErr)
		}
		freshAuth := fresh.Terminal.Auth
		parts := strings.Split(freshAuth.Token, ".")
		if len(parts) != 3 {
			t.Fatal("fresh generation credential is malformed")
		}
		payload, decodeErr := base64.RawURLEncoding.DecodeString(parts[1])
		var freshClaims struct {
			ExpectedGeneration uint64 `json:"expected_generation"`
		}
		if decodeErr != nil || json.Unmarshal(payload, &freshClaims) != nil || freshClaims.ExpectedGeneration != 2 {
			t.Fatalf("fresh credential expected_generation=%d", freshClaims.ExpectedGeneration)
		}
		return
	}
	// A join needs no server-to-host round trip: the grant is bound to the process generation the share was made at,
	// which the host enforces at attach. With the edge pointing nowhere it is still issued; the host's own report of
	// a restarted process ends the share, and the next join is refused.
	rejoinTeam, err := teams.NewService(store).Get(ctx, userID, teamID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = machineService.GrantTerminalSessionSharing(ctx, userID, teamID, ownerSharedTerminalID, teams.TerminalSessionGrantRequest{OperationID: "operation_terminal_rejoin_" + suffix, ExpectedGeneration: rejoinTeam.Generation, Audience: "selected_member", AccountID: sharedUser, Role: "viewer", Active: true}); err != nil {
		t.Fatal(err)
	}
	var sharedAt int64
	var edgeHost string
	if err = store.SQL().QueryRowContext(ctx, `SELECT terminal_process_generation FROM paperboat.team_resource_bindings WHERE team_id=$1 AND resource_kind='terminal_session' AND resource_id=$2 AND active`, teamID, ownerSharedTerminalID).Scan(&sharedAt); err != nil {
		t.Fatal(err)
	}
	if err = store.SQL().QueryRowContext(ctx, `SELECT public_host FROM paperboat.control_routes WHERE id=$1`, "network_route_"+suffix).Scan(&edgeHost); err != nil {
		t.Fatal(err)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.control_routes SET public_host='unreachable.invalid',managed_public_host='unreachable.invalid' WHERE id=$1`, "network_route_"+suffix); err != nil {
		t.Fatal(err)
	}
	rejoin, err := machineService.ConnectSharedTerminalSession(ctx, sharedUser, "network_shared_source_"+suffix, sharedCLI, ownerSharedTerminalID)
	if err != nil || !rejoin.Connectable {
		t.Fatalf("join with an unreachable edge: connectable=%v status=%q reason=%q err=%v", rejoin.Connectable, rejoin.Status, rejoin.Reason, err)
	}
	rejoinParts := strings.Split(rejoin.Terminal.Auth.Token, ".")
	var rejoinClaims struct {
		ExpectedGeneration int64 `json:"expected_generation"`
	}
	if payload, decodeErr := base64.RawURLEncoding.DecodeString(rejoinParts[1]); decodeErr != nil || json.Unmarshal(payload, &rejoinClaims) != nil || rejoinClaims.ExpectedGeneration != sharedAt {
		t.Fatalf("join grant expected_generation=%d, want the shared generation %d", rejoinClaims.ExpectedGeneration, sharedAt)
	}
	report := func(generation int64) {
		t.Helper()
		if _, err := machineService.RecordTerminalStates(ctx, envID, machineID, false, []usermachines.TerminalStateObservation{{ID: ownerSharedTerminalID, State: "running", Generation: uint64(generation)}}); err != nil {
			t.Fatal(err)
		}
	}
	report(sharedAt)
	if same, sameErr := machineService.ConnectSharedTerminalSession(ctx, sharedUser, "network_shared_source_"+suffix, sharedCLI, ownerSharedTerminalID); sameErr != nil || !same.Connectable {
		t.Fatalf("join after a same-generation report: connectable=%v err=%v", same.Connectable, sameErr)
	}
	report(sharedAt + 1)
	var stillShared bool
	if err = store.SQL().QueryRowContext(ctx, `SELECT active FROM paperboat.team_resource_bindings WHERE team_id=$1 AND resource_kind='terminal_session' AND resource_id=$2`, teamID, ownerSharedTerminalID).Scan(&stillShared); err != nil || stillShared {
		t.Fatalf("share after the host reported a restart: active=%v err=%v", stillShared, err)
	}
	if stale, staleErr := machineService.ConnectSharedTerminalSession(ctx, sharedUser, "network_shared_source_"+suffix, sharedCLI, ownerSharedTerminalID); !errors.Is(staleErr, usermachines.ErrTerminalSessionNotFound) || stale.Connectable {
		t.Fatalf("join after a restart: connectable=%v err=%v", stale.Connectable, staleErr)
	}
	// Sharing needs no edge either: with the edge still unreachable, a new share binds the generation the host
	// last reported, while that report is fresh (3 hours, as for the running state).
	regrant := func(operation string) error {
		t.Helper()
		team, teamErr := teams.NewService(store).Get(ctx, userID, teamID)
		if teamErr != nil {
			t.Fatal(teamErr)
		}
		_, grantErr := machineService.GrantTerminalSessionSharing(ctx, userID, teamID, ownerSharedTerminalID, teams.TerminalSessionGrantRequest{OperationID: operation + suffix, ExpectedGeneration: team.Generation, Audience: "selected_member", AccountID: sharedUser, Role: "viewer", Active: true})
		return grantErr
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machine_terminal_sessions SET last_runtime_sync_at=now()-interval '4 hours' WHERE id=$1`, ownerSharedTerminalID); err != nil {
		t.Fatal(err)
	}
	if err = regrant("operation_terminal_stale_report_"); !errors.Is(err, usermachines.ErrMachineCapabilityUnavailable) {
		t.Fatalf("share on a stale report with no live look: %v", err)
	}
	report(sharedAt + 1)
	if err = regrant("operation_terminal_reported_"); err != nil {
		t.Fatalf("share from the host's report with the edge unreachable: %v", err)
	}
	var reportedAt int64
	if err = store.SQL().QueryRowContext(ctx, `SELECT terminal_process_generation FROM paperboat.team_resource_bindings WHERE team_id=$1 AND resource_kind='terminal_session' AND resource_id=$2 AND active`, teamID, ownerSharedTerminalID).Scan(&reportedAt); err != nil || reportedAt != sharedAt+1 {
		t.Fatalf("share bound generation %d (err %v), want the reported %d", reportedAt, err, sharedAt+1)
	}
	report(sharedAt + 2) // and the host's next restart ends it, as before
	if err = store.SQL().QueryRowContext(ctx, `SELECT active FROM paperboat.team_resource_bindings WHERE team_id=$1 AND resource_kind='terminal_session' AND resource_id=$2`, teamID, ownerSharedTerminalID).Scan(&stillShared); err != nil || stillShared {
		t.Fatalf("reported share after a restart: active=%v err=%v", stillShared, err)
	}
	// A grant that read n+1 before the host's report of n+2 was stored is refused inside its transaction, not bound
	// to a process that is gone.
	racedTeam, err := teams.NewService(store).Get(ctx, userID, teamID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = teams.NewService(store).GrantTerminalSession(ctx, userID, teamID, teams.TerminalSessionGrantRequest{OperationID: "operation_terminal_raced_" + suffix, ExpectedGeneration: racedTeam.Generation, TerminalSessionID: ownerSharedTerminalID, RuntimeGeneration: uint64(sharedAt + 1), Audience: "selected_member", AccountID: sharedUser, Role: "viewer", Active: true}); !errors.Is(err, teams.ErrTerminalProcessChanged) {
		t.Fatalf("share at a generation the host has left: %v", err)
	}
	// A late report of an older generation neither rolls the stored one back nor ends the current share.
	if err = regrant("operation_terminal_current_"); err != nil {
		t.Fatalf("share at the current generation: %v", err)
	}
	report(sharedAt + 1)
	var stored int64
	if err = store.SQL().QueryRowContext(ctx, `SELECT b.active,s.runtime_generation FROM paperboat.team_resource_bindings b JOIN paperboat.user_machine_terminal_sessions s ON s.id=b.resource_id WHERE b.team_id=$1 AND b.resource_kind='terminal_session' AND b.resource_id=$2`, teamID, ownerSharedTerminalID).Scan(&stillShared, &stored); err != nil || !stillShared || stored != sharedAt+2 {
		t.Fatalf("after a late older report: active=%v stored generation=%d err=%v, want active at %d", stillShared, stored, err, sharedAt+2)
	}
	report(sharedAt + 3)
	if err = store.SQL().QueryRowContext(ctx, `SELECT active FROM paperboat.team_resource_bindings WHERE team_id=$1 AND resource_kind='terminal_session' AND resource_id=$2`, teamID, ownerSharedTerminalID).Scan(&stillShared); err != nil || stillShared {
		t.Fatalf("current share after a restart: active=%v err=%v", stillShared, err)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.control_routes SET public_host=$2,managed_public_host=$2 WHERE id=$1`, "network_route_"+suffix, edgeHost); err != nil {
		t.Fatal(err)
	}
	inbox, err := teaminbox.New(store, config.Default().Access.FileTransfer)
	if err != nil {
		t.Fatal(err)
	}
	machineService.ConfigureTeamInbox(inbox)
	refreshRuntimeCarrier()
	if _, err = machineService.FileTransferDescriptor(sharedScope, sharedUser, "network_shared_source_"+suffix, machineID, sharedCLI, "", usermachines.TransferIntent{Mode: "automatic", DeclaredBytes: 1}); !errors.Is(err, teaminbox.ErrPending) {
		t.Fatalf("cross-account descriptor without acceptance error=%v", err)
	}
	filePayload := []byte("server-issued-native-file")
	fileList := bytes.Repeat([]byte{7}, 1052) // the server reads only the sealed list's length and digest
	fileBatchID := "shared-native-batch-" + suffix
	fileRequest, err := inbox.Create(ctx, teaminbox.RequestInput{
		RequestID: "network_inbox_" + suffix, OperationID: "network_inbox_create_" + suffix,
		SenderAccount: sharedUser, SourceMachineID: "network_shared_source_" + suffix,
		DestinationMachineID: machineID, BatchID: fileBatchID,
		SealedManifest: fileList, FileCount: 1, TotalBytes: int64(len(filePayload)),
		ExpiresAt: now.Add(5 * time.Minute),
	})
	if err != nil || fileRequest.Status != "pending" {
		t.Fatalf("manual Inbox request status=%q error=%v", fileRequest.Status, err)
	}
	refreshRuntimeCarrier()
	if _, err = machineService.FileTransferDescriptorForRequest(sharedScope, sharedUser, "network_shared_source_"+suffix, machineID, sharedCLI, "", fileRequest.RequestID, fileRequest.ManifestDigest, usermachines.TransferIntent{Mode: "automatic", DeclaredBytes: fileRequest.TotalBytes}); !errors.Is(err, teaminbox.ErrPending) {
		t.Fatalf("pending Inbox descriptor error=%v", err)
	}
	if _, err = inbox.Decide(ctx, userID, fileRequest.RequestID, "approved", fileRequest.DecisionGeneration); err != nil {
		t.Fatal(err)
	}
	ownRequest, err := inbox.Create(ctx, teaminbox.RequestInput{
		RequestID: "network_own_inbox_" + suffix, OperationID: "network_own_inbox_create_" + suffix,
		SenderAccount: userID, SourceMachineID: "network_owner_source_" + suffix,
		DestinationMachineID: machineID, BatchID: "own-" + fileBatchID, FileCount: 1, TotalBytes: fileRequest.TotalBytes,
		ExpiresAt: now.Add(5 * time.Minute),
	})
	if err != nil || ownRequest.Status != "not_required" {
		t.Fatalf("own-machine Inbox status=%q error=%v", ownRequest.Status, err)
	}
	refreshRuntimeCarrier()
	if _, err = machineService.FileTransferDescriptor(ctx, userID, "network_owner_source_"+suffix, machineID, cliID, "", usermachines.TransferIntent{Mode: "automatic", DeclaredBytes: 1}); err != nil {
		t.Fatalf("own-machine descriptor without acceptance: %v", err)
	}
	refreshRuntimeCarrier()
	// The signed bound is the accepted manifest's total: another declared size is refused, and
	// the refusal does not use up the approval.
	if _, err := machineService.FileTransferDescriptorForRequest(sharedScope, sharedUser, "network_shared_source_"+suffix, machineID, sharedCLI, "", fileRequest.RequestID, fileRequest.ManifestDigest, usermachines.TransferIntent{Mode: "automatic", DeclaredBytes: fileRequest.TotalBytes + 1}); !errors.Is(err, usermachines.ErrInvalidTransferIntent) {
		t.Fatalf("declared size other than the manifest total: %v", err)
	}
	refreshRuntimeCarrier()
	fileDescriptor, err := machineService.FileTransferDescriptorForRequest(sharedScope, sharedUser, "network_shared_source_"+suffix, machineID, sharedCLI, "", fileRequest.RequestID, fileRequest.ManifestDigest, usermachines.TransferIntent{Mode: "automatic", DeclaredBytes: fileRequest.TotalBytes})
	if err != nil {
		t.Fatal(err)
	}
	// The receiving machine compares the sender's list with the number of files and the size that were approved.
	if claims, err := provider.VerifyCredential(fileDescriptor.Auth.Token, "https://api.example.test", "file_transfer", time.Now().UTC()); err != nil || claims.ApprovedFiles != 1 || claims.ApprovedBytes != fileRequest.TotalBytes {
		t.Fatalf("file credential approves %d files, %d bytes (%v)", claims.ApprovedFiles, claims.ApprovedBytes, err)
	}
	sharedConfig, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_shared_config_" + suffix, UserID: sharedUser, EndpointID: sharedCLI})
	if err != nil {
		t.Fatal(err)
	}
	assertNetworkScope(t, sharedConfig.Configuration, "machine_access", sharedAccess, "exec")
	terminalAccess := terminalDescriptor.Terminal.Auth.AccessSessionID
	assertNetworkScope(t, sharedConfig.Configuration, "machine_access", terminalAccess, "terminal")
	assertNetworkScope(t, sharedConfig.Configuration, "machine_access", fileDescriptor.Auth.AccessSessionID, "file_transfer")
	assertNetworkPeerAccount(t, sharedConfig.Configuration, machineID, userID)
	assertNoNetworkCapability(t, sharedConfig.Configuration, "private_access")
	ownerSharedConfig, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_owner_shared_" + suffix, UserID: userID, EndpointID: cliID})
	if err != nil {
		t.Fatal(err)
	}
	machineSharedConfig, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_machine_shared_" + suffix, UserID: userID, EndpointID: machineID})
	if err != nil {
		t.Fatal(err)
	}
	assertNetworkPeerAccount(t, machineSharedConfig.Configuration, sharedCLI, sharedUser)
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET configured_capabilities=array_remove(configured_capabilities,'file_receive') WHERE id=$1`, machineID); err != nil {
		t.Fatal(err)
	}
	sharedMachineDisabled, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_shared_file_disabled_" + suffix, UserID: sharedUser, EndpointID: sharedCLI})
	if err != nil {
		t.Fatal(err)
	}
	machineMachineDisabled, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_machine_file_disabled_" + suffix, UserID: userID, EndpointID: machineID})
	if err != nil {
		t.Fatal(err)
	}
	assertNoNetworkCapability(t, sharedMachineDisabled.Configuration, "file_transfer")
	refreshRuntimeCarrier()
	if _, err = machineService.FileTransferDescriptor(sharedScope, sharedUser, "network_shared_source_"+suffix, machineID, sharedCLI, "", usermachines.TransferIntent{Mode: "automatic", DeclaredBytes: 1}); !errors.Is(err, usermachines.ErrMachineCapabilityUnavailable) {
		t.Fatalf("disabled file receive descriptor error=%v", err)
	}
	teamstest.SetMachineAccess(t, store, teamID, machineID, sharedUser)
	withdrawnShared, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_shared_withdrawn_" + suffix, UserID: sharedUser, EndpointID: sharedCLI})
	if err != nil {
		t.Fatal(err)
	}
	assertNetworkConfig(t, withdrawnShared.Configuration, sharedCLI, "", "", 0)
	machineWithdrawnConfig, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_machine_shared_withdrawn_" + suffix, UserID: userID, EndpointID: machineID})
	if err != nil {
		t.Fatal(err)
	}
	assertNoNetworkPeer(t, machineWithdrawnConfig.Configuration, sharedCLI)
	teamstest.SetMachineAccess(t, store, teamID, machineID, sharedUser, "terminal", "exec", "managed_ssh", "files")
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, machineID, teamID); err != nil {
		t.Fatal(err)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.teams SET owner_account=$2,generation=generation+1 WHERE team_id=$1`, teamID, sharedUser); err != nil {
		t.Fatal(err)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, teamID, userID); err != nil {
		t.Fatal(err)
	}
	refreshRuntimeCarrier()
	finalSharedExec, err := machineService.ExecDescriptor(sharedScope, sharedUser, "network_shared_source_"+suffix, machineID, sharedCLI, "operation_shared_after_owner_left_"+suffix)
	if err != nil {
		t.Fatal(err)
	}
	finalSharedConfig, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_shared_after_owner_left_config_" + suffix, UserID: sharedUser, EndpointID: sharedCLI})
	if err != nil {
		t.Fatal(err)
	}
	finalMachineConfig, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_machine_after_owner_left_config_" + suffix, UserID: userID, EndpointID: machineID})
	if err != nil {
		t.Fatal(err)
	}
	removedOwnerConfig, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_removed_owner_config_" + suffix, UserID: userID, EndpointID: cliID})
	if err != nil {
		t.Fatal(err)
	}
	assertNetworkScope(t, finalSharedConfig.Configuration, "machine_access", finalSharedExec.Auth.AccessSessionID, "exec")
	assertNoNetworkPeer(t, removedOwnerConfig.Configuration, machineID)
	ownerAccessID := ownerExecDescriptor.Auth.AccessSessionID
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machine_access_sessions SET state='revoked',revoked_at=$2,revocation_reason='fixture_complete',updated_at=$2 WHERE id=$1`, ownerAccessID, now); err != nil {
		t.Fatal(err)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machine_access_sessions SET expires_at=$2,updated_at=$3 WHERE id=$1`, accessID, now.Add(-time.Second), now); err != nil {
		t.Fatal(err)
	}
	expired, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_config_expired_" + suffix, UserID: userID, EndpointID: cliID})
	if err != nil {
		t.Fatal(err)
	}
	// The machine is team-owned now and this account has left the team.
	// Personal-network admission must not survive through its former owner.
	assertNetworkConfig(t, expired.Configuration, cliID, "", "", 0)
	assertRelayGrant(t, expired.RelayGrants, userID, cliID, regionalNodeID, "epoch_"+suffix, 1, cliPublic, cliDisco, cliFingerprint, 0)
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machine_access_sessions SET expires_at=$2,updated_at=$3 WHERE id=$1`, accessID, grantExpiry, now); err != nil {
		t.Fatal(err)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machine_access_sessions SET state='revoked',revoked_at=$2,revocation_reason='test',updated_at=$2 WHERE id=$1`, accessID, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	revoked, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_config_revoked_" + suffix, UserID: userID, EndpointID: cliID})
	if err != nil {
		t.Fatal(err)
	}
	assertNetworkConfig(t, revoked.Configuration, cliID, "", "", 0)
	assertRelayGrant(t, revoked.RelayGrants, userID, cliID, regionalNodeID, "epoch_"+suffix, 1, cliPublic, cliDisco, cliFingerprint, 0)
	if networkGeneration(t, revoked.Configuration) <= networkGeneration(t, cliConfig.Configuration) {
		t.Fatal("revocation did not advance configuration generation")
	}
	// The team's machine goes on when its enroller's account ends; a personal one stops with the account.
	enroller := func(status, owningTeam string) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.users SET status=$2 WHERE id=$1`, userID, status); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET owner_team_id=nullif($2,'') WHERE id=$1`, machineID, owningTeam); err != nil {
			t.Fatal(err)
		}
	}
	for _, status := range []string{"suspended", "deleted"} {
		enroller(status, teamID)
		machineGoesOn, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_enroller_" + status + suffix, UserID: userID, EndpointID: machineID})
		if err != nil {
			t.Fatalf("the team's machine, its enroller %s: %v", status, err)
		}
		assertNetworkPeerAccount(t, machineGoesOn.Configuration, sharedCLI, sharedUser)
		memberGoesOn, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_enroller_member_" + status + suffix, UserID: sharedUser, EndpointID: sharedCLI})
		if err != nil {
			t.Fatal(err)
		}
		assertNetworkPeerAccount(t, memberGoesOn.Configuration, machineID, userID)
		refreshRuntimeCarrier()
		if _, err := machineService.ExecDescriptor(sharedScope, sharedUser, "network_shared_source_"+suffix, machineID, sharedCLI, "operation_enroller_exec_"+status+suffix); err != nil {
			t.Errorf("exec on the team's machine, its enroller %s: %v", status, err)
		}
		if _, err := identityService.MachineTransportSigner(ctx, userID, machineID, time.Now().UTC()); err != nil {
			t.Errorf("the machine's key, its enroller %s: %v", status, err)
		}
		if keys, err := identityService.TransportKeys(ctx, userID, time.Now().UTC()); err != nil || len(keys.Keys) != 1 {
			t.Errorf("signers with the enroller %s: %d, %v; want the machine's only", status, len(keys.Keys), err)
		}
		enroller(status, "")
		if _, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_enroller_own_" + status + suffix, UserID: userID, EndpointID: machineID}); err == nil {
			t.Errorf("a personal machine of a %s account still gets its peers", status)
		}
	}
	enroller("active", teamID)
	if _, err = identityService.Revoke(ctx, "operation_machine_revoke_"+suffix, userID, machineID, 1, 1, "endpoint_removed", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err = service.Configuration(ctx, NetworkConfigRequest{OperationID: "operation_config_machine_denied_" + suffix, UserID: userID, EndpointID: machineID}); !errors.Is(err, ErrDenied) {
		t.Fatalf("revoked machine identity=%v", err)
	}

	fixturePath := os.Getenv("PAPERBOAT_SHARED_NETWORK_FIXTURE")
	if fixturePath == "" {
		fixturePath = os.Getenv("PAPERBOAT_NETWORK_FIXTURE")
	}
	if path := fixturePath; path != "" {
		fixture := map[string]any{"issuer": "https://api.example.test", "signing_key_id": "network-test", "signing_public_key": base64.RawURLEncoding.EncodeToString(signingPublic), "cli": networkFixtureBinding(t, cliConfig.Configuration), "machine": networkFixtureBinding(t, machineConfig.Configuration), "cli_private_key": base64.RawURLEncoding.EncodeToString(cliPrivate), "machine_private_key": base64.RawURLEncoding.EncodeToString(machinePrivate), "cli_configuration": cliConfig.Configuration, "machine_configuration": machineConfig.Configuration, "revoked_cli_configuration": revoked.Configuration}
		fixture["initial_cli_configuration"] = initialCLIConfig.Configuration
		fixture["initial_cli_private_key"] = base64.RawURLEncoding.EncodeToString(initialCLIPrivate)
		fixture["shared_cli"] = networkFixtureBinding(t, sharedConfig.Configuration)
		fixture["shared_cli_private_key"] = base64.RawURLEncoding.EncodeToString(sharedPrivate)
		fixture["shared_cli_configuration"] = sharedConfig.Configuration
		fixture["shared_cli_revoked_configuration"] = withdrawnShared.Configuration
		fixture["machine_shared_configuration"] = machineSharedConfig.Configuration
		fixture["shared_machine_disabled_configuration"] = sharedMachineDisabled.Configuration
		fixture["machine_machine_disabled_configuration"] = machineMachineDisabled.Configuration
		fixture["machine_shared_revoked_configuration"] = machineWithdrawnConfig.Configuration
		fixture["exec_descriptor"] = execDescriptor
		fixture["active_exec_descriptor"] = activeExecDescriptor
		fixture["after_disable_exec_descriptor"] = afterDisableExecDescriptor
		fixture["terminal_descriptor"] = terminalDescriptor
		fixture["terminal_viewer_descriptor"] = viewerTerminalDescriptor
		fixture["terminal_interactive_descriptor"] = interactiveTerminalDescriptor
		fixture["terminal_owner_descriptor"] = ownerSharedTerminalDescriptor
		fixture["terminal_viewer_jti"] = viewerJTI
		fixture["terminal_viewer_configuration"] = terminalViewerConfig.Configuration
		fixture["terminal_viewer_machine_configuration"] = terminalViewerMachineConfig.Configuration
		fixture["terminal_interactive_configuration"] = terminalInteractiveConfig.Configuration
		fixture["terminal_interactive_machine_configuration"] = terminalInteractiveMachineConfig.Configuration
		fixture["terminal_revoked_configuration"] = terminalRevokedConfig.Configuration
		fixture["file_descriptor"] = fileDescriptor
		fixture["file_batch_id"] = fileBatchID
		fixture["file_sealed_manifest"] = fileList
		fixture["owner_exec_descriptor"] = ownerExecDescriptor
		fixture["owner_shared_configuration"] = ownerSharedConfig.Configuration
		fixture["final_shared_exec_descriptor"] = finalSharedExec
		fixture["final_shared_configuration"] = finalSharedConfig.Configuration
		fixture["final_machine_configuration"] = finalMachineConfig.Configuration
		fixture["removed_owner_configuration"] = removedOwnerConfig.Configuration
		fixture["environment_id"] = envID
		fixture["helper_id"] = "network_helper_" + suffix
		fixture["owner_cli_tls_der"] = base64.RawURLEncoding.EncodeToString(cliTLSDER)
		fixture["owner_cli_tls_private"] = base64.RawURLEncoding.EncodeToString(cliTLSPrivate)
		fixture["shared_cli_tls_der"] = base64.RawURLEncoding.EncodeToString(sharedTLSDER)
		fixture["shared_cli_tls_private"] = base64.RawURLEncoding.EncodeToString(sharedTLSPrivate)
		fixture["machine_tls_der"] = base64.RawURLEncoding.EncodeToString(machineTLSDER)
		fixture["machine_tls_private"] = base64.RawURLEncoding.EncodeToString(machineTLSPrivate)
		raw, marshalErr := json.Marshal(fixture)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if err = os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
	}
	_ = cliPublic
}

func networkEndpointTLS(t *testing.T, label string, now time.Time) ([]byte, ed25519.PrivateKey, [32]byte) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: label}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
	if err != nil {
		t.Fatal(err)
	}
	var key [32]byte
	copy(key[:], public)
	return der, private, key
}
func networkCertificateWithKeys(t *testing.T, root ed25519.PrivateKey, account string, role wire.Role, endpoint string, generation, serial uint64, quic [32]byte, issued, expires time.Time) ([]byte, [32]byte) {
	t.Helper()
	payload := []byte{'P', 'B', 'E', 'C', 1}
	payload = binary.BigEndian.AppendUint16(payload, uint16(len(account)))
	payload = append(payload, account...)
	payload = append(payload, byte(role))
	payload = binary.BigEndian.AppendUint16(payload, uint16(len(endpoint)))
	payload = append(payload, endpoint...)
	payload = append(payload, quic[:]...)
	payload = binary.BigEndian.AppendUint64(payload, generation)
	payload = binary.BigEndian.AppendUint64(payload, serial)
	payload = binary.BigEndian.AppendUint64(payload, uint64(issued.Unix()))
	payload = binary.BigEndian.AppendUint64(payload, uint64(expires.Unix()))
	raw := append(payload, ed25519.Sign(root, payload)...)
	return raw, sha256.Sum256(raw)
}
func networkX25519Key(t *testing.T) ([]byte, []byte) {
	t.Helper()
	private := make([]byte, 32)
	if _, err := rand.Read(private); err != nil {
		t.Fatal(err)
	}
	private[0] &= 248
	private[31] &= 127
	private[31] |= 64
	public, err := curve25519.X25519(private, curve25519.Basepoint)
	if err != nil {
		t.Fatal(err)
	}
	return private, public
}

func networkDiscoPublic(t *testing.T, nodePrivate []byte) []byte {
	t.Helper()
	mac := hmac.New(sha256.New, nodePrivate)
	_, _ = mac.Write([]byte("github.com/tailscale/tailcat disco key v1"))
	discoPrivate := mac.Sum(nil)
	discoPrivate[0] &= 248
	discoPrivate[31] &= 127
	discoPrivate[31] |= 64
	public, err := curve25519.X25519(discoPrivate, curve25519.Basepoint)
	clear(discoPrivate)
	if err != nil {
		t.Fatal(err)
	}
	return public
}
func networkClaims(t *testing.T, token string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("jwt parts=%d", len(parts))
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err = json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	return claims
}
func networkFixtureBinding(t *testing.T, token string) any { return networkClaims(t, token)["self"] }
func networkGeneration(t *testing.T, token string) float64 {
	return networkClaims(t, token)["generation"].(float64)
}
func assertRegionalCandidates(t *testing.T, token, accountID, endpointID, nodeID string, count int) {
	t.Helper()
	claims := networkClaims(t, token)
	if claims["schema"] != "paperboat.regional-candidates.v1" || claims["aud"] != "paperboat-regional-candidates" || claims["account_id"] != accountID || claims["endpoint_id"] != endpointID {
		t.Fatalf("regional binding=%v", claims)
	}
	nodes := claims["nodes"].([]any)
	if len(nodes) != count || count > 0 && nodes[0].(map[string]any)["node_id"] != nodeID {
		t.Fatalf("regional nodes=%v", nodes)
	}
	if claims["exp"].(float64)-claims["iat"].(float64) != relaylimits.MaxGrantLifetime.Seconds() {
		t.Fatalf("regional validity=%v", claims)
	}
}
func assertRelayGrant(t *testing.T, tokens []string, accountID, endpointID, nodeID, processEpoch string, nodeGeneration int64, selfKey, selfDisco []byte, fingerprint [32]byte, memberships int) {
	t.Helper()
	if len(tokens) != 1 {
		t.Fatalf("relay grants=%d", len(tokens))
	}
	claims := networkClaims(t, tokens[0])
	if claims["version"] != float64(1) || claims["aud"] != "paperboat-relay" || claims["account_id"] != accountID || claims["endpoint_id"] != endpointID || claims["node_id"] != nodeID || claims["process_epoch"] != processEpoch || claims["node_generation"] != float64(nodeGeneration) {
		t.Fatalf("relay binding=%v", claims)
	}
	if claims["wireguard_public_key"] != base64.RawURLEncoding.EncodeToString(selfKey) || claims["disco_public_key"] != base64.RawURLEncoding.EncodeToString(selfDisco) || claims["quic_certificate_fingerprint"] != hex.EncodeToString(fingerprint[:]) || claims["exp"].(float64)-claims["iat"].(float64) != relaylimits.MaxGrantLifetime.Seconds() {
		t.Fatalf("relay identity/lifetime=%v", claims)
	}
	if _, has := claims["peer_relay"]; has {
		t.Fatalf("relay grant carries a peer relay descriptor: %v", claims)
	}
	// Memberships, never a peer list or control keys (PLAN 3b "Relay pair authorization by membership").
	if peers, _ := claims["peers"].([]any); len(peers) != 0 || claims["relay_control_peers"] != nil {
		t.Fatalf("relay peers=%v control=%v", claims["peers"], claims["relay_control_peers"])
	}
	got, _ := claims["memberships"].([]any)
	if len(got) != memberships {
		t.Fatalf("relay memberships=%v, want %d", got, memberships)
	}
	for _, raw := range got {
		if m := raw.(map[string]any); m["resource_kind"] == "machine_network" && m["resource_id"] != peernetwork.AccountNetworkID(accountID) {
			t.Fatalf("mesh membership %v is not the account network", m)
		}
	}
}
func assertNetworkConfig(t *testing.T, token, self, peer, direction string, scopeCount int) {
	t.Helper()
	claims := networkClaims(t, token)
	binding := claims["self"].(map[string]any)
	if binding["endpoint_id"] != self {
		t.Fatalf("self=%v", binding)
	}
	peers := claims["peers"].([]any)
	if peer == "" {
		if len(peers) != 0 {
			t.Fatalf("peers=%v", peers)
		}
		return
	}
	if len(peers) != 1 {
		t.Fatalf("peers=%v", peers)
	}
	entry := peers[0].(map[string]any)
	if entry["identity"].(map[string]any)["endpoint_id"] != peer {
		t.Fatalf("peer=%v", entry)
	}
	scopes := entry["scopes"].([]any)
	if len(scopes) != scopeCount {
		t.Fatalf("scopes=%v", scopes)
	}
	for _, raw := range scopes {
		if raw.(map[string]any)["direction"] != direction {
			t.Fatalf("scope=%v", raw)
		}
	}
}

func assertNetworkScope(t *testing.T, token, kind, resourceID, capability string) {
	t.Helper()
	claims := networkClaims(t, token)
	for _, rawPeer := range claims["peers"].([]any) {
		for _, rawScope := range rawPeer.(map[string]any)["scopes"].([]any) {
			scope := rawScope.(map[string]any)
			if scope["resource_kind"] == kind && scope["resource_id"] == resourceID && scope["capability"] == capability {
				return
			}
		}
	}
	t.Fatalf("scope %s/%s capability %s not found", kind, resourceID, capability)
}

func assertNoNetworkScope(t *testing.T, token, kind, resourceID, capability string) {
	t.Helper()
	claims := networkClaims(t, token)
	for _, rawPeer := range claims["peers"].([]any) {
		for _, rawScope := range rawPeer.(map[string]any)["scopes"].([]any) {
			scope := rawScope.(map[string]any)
			if scope["resource_kind"] == kind && scope["resource_id"] == resourceID && scope["capability"] == capability {
				t.Fatalf("unexpected scope %s/%s capability %s", kind, resourceID, capability)
			}
		}
	}
}

func assertNetworkPeerAccount(t *testing.T, token, endpointID, accountID string) {
	t.Helper()
	for _, rawPeer := range networkClaims(t, token)["peers"].([]any) {
		identity := rawPeer.(map[string]any)["identity"].(map[string]any)
		if identity["endpoint_id"] == endpointID {
			if identity["account_id"] != accountID {
				t.Fatalf("peer account=%v want=%s", identity, accountID)
			}
			return
		}
	}
	t.Fatalf("peer %s not found", endpointID)
}

func assertNoNetworkCapability(t *testing.T, token, capability string) {
	t.Helper()
	for _, rawPeer := range networkClaims(t, token)["peers"].([]any) {
		for _, rawScope := range rawPeer.(map[string]any)["scopes"].([]any) {
			if rawScope.(map[string]any)["capability"] == capability {
				t.Fatalf("unexpected capability %s", capability)
			}
		}
	}
}

func assertNoNetworkPeer(t *testing.T, token, endpointID string) {
	t.Helper()
	for _, rawPeer := range networkClaims(t, token)["peers"].([]any) {
		if rawPeer.(map[string]any)["identity"].(map[string]any)["endpoint_id"] == endpointID {
			t.Fatalf("unexpected peer %s", endpointID)
		}
	}
}

// terminalSnapshotRuntime serves the helper runtime terminal frame protocol (hello/welcome, then one
// request answered with the session's snapshot) over TLS, and returns the host:port to use as the
// runtime route's public host plus an HTTP client that trusts it.
func terminalSnapshotRuntime(t *testing.T, sessionID string) (string, *http.Client) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/runtime" || !strings.HasPrefix(request.Header.Get("Authorization"), "Bearer ") {
			http.Error(writer, "invalid request", http.StatusUnauthorized)
			return
		}
		connection, err := websocket.Accept(writer, request, &websocket.AcceptOptions{Subprotocols: []string{"paperboat.terminal.v1"}})
		if err != nil {
			return
		}
		defer connection.Close(websocket.StatusNormalClosure, "complete")
		type frame struct {
			Type      string          `json:"type"`
			RequestID string          `json:"request_id"`
			Version   string          `json:"version"`
			Payload   json.RawMessage `json:"payload,omitempty"`
		}
		read := func() (frame, bool) {
			_, data, readErr := connection.Read(request.Context())
			var value frame
			return value, readErr == nil && json.Unmarshal(data, &value) == nil
		}
		write := func(value frame) bool {
			encoded, _ := json.Marshal(value)
			return connection.Write(request.Context(), websocket.MessageText, encoded) == nil
		}
		hello, ok := read()
		if !ok {
			return
		}
		welcome, _ := json.Marshal(map[string]any{"version": "1.0", "capabilities": []string{"terminal.v1", "health.v1"}})
		if !write(frame{Type: "welcome", RequestID: hello.RequestID, Version: "1.0", Payload: welcome}) {
			return
		}
		operation, ok := read()
		if !ok {
			return
		}
		snapshot, _ := json.Marshal(map[string]any{"result": map[string]any{
			"id": sessionID, "name": "owner-shared-shell", "cwd": "/workspace", "dimensions": map[string]any{"columns": 80, "rows": 24},
			"state": "running", "generation": 1, "earliest_sequence": 0, "latest_sequence": 1,
		}, "replay": false})
		write(frame{Type: "response", RequestID: operation.RequestID, Version: "1.0", Payload: snapshot})
	}))
	t.Cleanup(server.Close)
	return strings.TrimPrefix(server.URL, "https://"), server.Client()
}
