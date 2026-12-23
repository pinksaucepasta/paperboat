package tunnelv1

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
	tunnelshared "github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

func TestValidateSubdomain(t *testing.T) {
	reserved := map[string]struct{}{"www": {}, "admin": {}}
	for label, want := range map[string]error{
		"helloworld":            nil,
		"a1b":                   nil,
		"my-app-2":              nil,
		strings.Repeat("a", 63): nil,
		"ab":                    ErrSubdomainInvalid,
		strings.Repeat("a", 64): ErrSubdomainInvalid,
		"Hello":                 ErrSubdomainInvalid,
		"-abc":                  ErrSubdomainInvalid,
		"abc-":                  ErrSubdomainInvalid,
		"a.b":                   ErrSubdomainInvalid,
		"a_b":                   ErrSubdomainInvalid,
		"héllo":                 ErrSubdomainInvalid,
		"":                      ErrSubdomainInvalid,
		"12345":                 ErrSubdomainInvalid,
		"xn--bcher-kva":         ErrSubdomainInvalid,
		"www":                   ErrSubdomainReserved,
		"admin":                 ErrSubdomainReserved,
	} {
		if err := validateSubdomain(label, reserved); !errors.Is(err, want) || (want == nil && err != nil) {
			t.Errorf("validateSubdomain(%q) = %v, want %v", label, err, want)
		}
	}
	if _, err := reservedSet([]string{"Bad"}); err == nil {
		t.Fatal("an invalid reserved label was accepted")
	}
	// The custom-domain routing target stays reserved even when the configured list leaves it out.
	set, err := reservedSet([]string{"www"})
	if err != nil || validateSubdomain(workspacedomain.RoutingLabel, set) != ErrSubdomainReserved {
		t.Fatalf("routing label %q is not reserved: %v", workspacedomain.RoutingLabel, err)
	}
}

func TestCheckSubdomainAnswersEveryReason(t *testing.T) {
	repository := &fakeTunnelRepository{tunnel: dbsqlc.Tunnel{ID: "tun_1", AccountID: "acct_1", StableEndpoint: "https://eager-purple-lantern-7514.tunnels.example.test"}}
	service := testService(t, repository, sequentialID())
	for _, tc := range []struct {
		label, reason string
		taken         bool
		available     bool
	}{
		{label: "helloworld", available: true},
		{label: "helloworld", reason: "taken", taken: true},
		{label: "admin", reason: "reserved"},
		{label: "Hello", reason: "invalid"},
		{label: "eager-purple-lantern-7514", reason: "current"},
	} {
		repository.addressTaken = tc.taken
		got, err := service.CheckSubdomain(context.Background(), testRequest(false), "tun_1", tc.label, "")
		if err != nil || got.Available != tc.available || got.Reason != tc.reason {
			t.Errorf("CheckSubdomain(%q) = %+v, %v; want available=%v reason=%q", tc.label, got, err, tc.available, tc.reason)
		}
		if tc.available && repository.checkedLabel != "helloworld" {
			t.Errorf("checked label %q", repository.checkedLabel)
		}
	}
}

func TestPatchTunnelRejectsInvalidAndReservedSubdomainBeforeTheRepository(t *testing.T) {
	repository := &fakeTunnelRepository{}
	service := testService(t, repository, sequentialID())
	for label, want := range map[string]error{"Bad Name": ErrSubdomainInvalid, "www": ErrSubdomainReserved} {
		label := label
		_, err := service.PatchTunnel(context.Background(), testRequest(false), "tun_1", PatchTunnelRequest{
			Subdomain: &label, MutationInput: MutationInput{ExpectedGeneration: 1, IdempotencyKey: "op_patch_1", RequestHash: testHash()},
		})
		if !errors.Is(err, want) || repository.patch.TunnelID != "" {
			t.Fatalf("%q: err=%v patch reached repository=%+v", label, err, repository.patch)
		}
	}
}

// A self-hosted workspace's tunnel has no managed address: the answer says where its address is set instead.
func TestCheckSubdomainSaysASelfHostedTunnelHasNoManagedAddress(t *testing.T) {
	repository := &fakeTunnelRepository{tunnel: dbsqlc.Tunnel{ID: "tun_1", AccountID: "acct_1", StableEndpoint: "https://eager.tunnels.example.test"}, addressSelfHost: true}
	service := testService(t, repository, sequentialID())
	got, err := service.CheckSubdomain(context.Background(), testRequest(false), "tun_1", "helloworld", "")
	if err != nil || got.Available || got.Reason != "unavailable" || !strings.Contains(got.Message, "pb tunnel domain add") {
		t.Fatalf("CheckSubdomain = %+v, %v", got, err)
	}
}

// The tunnel views carry the address change in progress (or the failed one) the repository reports.
func TestGetTunnelCarriesTheAddressChange(t *testing.T) {
	change := tunnelshared.AddressChange{State: "moving", Hostname: "helloworld.tunnels.example.test"}
	repository := &fakeTunnelRepository{tunnel: dbsqlc.Tunnel{ID: "tun_1", AccountID: "acct_1", StableEndpoint: "https://eager.tunnels.example.test"}, addressChanges: map[string]tunnelshared.AddressChange{"tun_1": change}}
	service := testService(t, repository, sequentialID())
	got, err := service.GetTunnel(context.Background(), testRequest(false), "tun_1")
	if err != nil || got.AddressChange == nil || *got.AddressChange != change {
		t.Fatalf("GetTunnel address change = %+v, %v", got.AddressChange, err)
	}
	repository.addressChanges = nil
	if got, err := service.GetTunnel(context.Background(), testRequest(false), "tun_1"); err != nil || got.AddressChange != nil {
		t.Fatalf("a tunnel with no change = %+v, %v", got.AddressChange, err)
	}
}

func TestCheckSubdomainErrorsAreNotAnswers(t *testing.T) {
	repository := &fakeTunnelRepository{tunnel: dbsqlc.Tunnel{ID: "tun_1", AccountID: "acct_1", StableEndpoint: "https://eager.tunnels.example.test"}}
	service := testService(t, repository, sequentialID())
	repository.managementErr = ErrNotFound
	if _, err := service.CheckSubdomain(context.Background(), testRequest(false), "prv_1", "helloworld", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a preview or unknown ID = %v, want ErrNotFound", err)
	}
	repository.managementErr = nil
	cause := errors.New("database is down")
	repository.addressErr = cause
	if _, err := service.CheckSubdomain(context.Background(), testRequest(false), "tun_1", "helloworld", ""); !errors.Is(err, cause) {
		t.Fatalf("a failed lookup = %v, want the cause", err)
	}
	request := testRequest(false)
	request.Actor.Scopes = []string{"tunnels:read"}
	if _, err := service.CheckSubdomain(context.Background(), request, "tun_1", "helloworld", ""); err == nil {
		t.Fatal("a read-only actor could probe names")
	}
}

func TestSharedActorsCannotChangeAnAddress(t *testing.T) {
	repository := &fakeTunnelRepository{tunnel: dbsqlc.Tunnel{ID: "tun_1", AccountID: "acct_1"}, managementOwner: "acct_1", managementShared: true}
	service := testService(t, repository, sequentialID())
	label := "helloworld"
	if _, err := service.PatchTunnel(context.Background(), testRequest(false), "tun_1", PatchTunnelRequest{
		Subdomain: &label, MutationInput: MutationInput{ExpectedGeneration: 1, IdempotencyKey: "op_patch_1", RequestHash: testHash()},
	}); !errors.Is(err, previewtunnelapi.ErrForbidden) || repository.patch.TunnelID != "" {
		t.Fatalf("shared patch = %v (reached repository: %v)", err, repository.patch.TunnelID != "")
	}
	if _, err := service.CheckSubdomain(context.Background(), testRequest(false), "tun_1", label, ""); !errors.Is(err, previewtunnelapi.ErrForbidden) {
		t.Fatalf("shared check = %v", err)
	}
}

// The shipped reserved list must load: an invalid entry stops the server at startup.
func TestDefaultReservedSubdomainsAreValidLabels(t *testing.T) {
	list := config.Default().Tunnel.ReservedSubdomains
	if len(list) == 0 {
		t.Fatal("no default reserved subdomains")
	}
	if _, err := reservedSet(list); err != nil {
		t.Fatal(err)
	}
}

// The name typed for a new tunnel is its address from the start; a taken one is said, never replaced by a random address.
func TestCreateTunnelAtAChosenSubdomain(t *testing.T) {
	repository := &fakeTunnelRepository{}
	service := testService(t, repository, sequentialID())
	if got, err := service.CheckSubdomain(context.Background(), testRequest(false), "", "my-app", "http"); err != nil || !got.Available || !strings.HasPrefix(repository.checkedLabel, "my-app.") {
		t.Fatalf("new address %q = %+v, %v", repository.checkedLabel, got, err)
	}
	host := repository.checkedLabel
	if got, err := service.CheckSubdomain(context.Background(), testRequest(false), "", "", "http"); err != nil || !got.Available || "my-app."+got.Domain != host {
		t.Fatalf("the domain alone = %+v, %v; want the one of %q", got, err, host)
	}
	if _, err := service.CheckSubdomain(context.Background(), testRequest(false), "", "my-app", ""); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("without a protocol: %v", err)
	}
	// A TCP or UDP tunnel has no name of its own: its address is its region and port.
	if got, err := service.CheckSubdomain(context.Background(), testRequest(false), "", "my-app", "tcp"); err != nil || got.Available || got.Domain != "" || got.Message != FixedAddressMessage {
		t.Fatalf("a name for a port = %+v, %v", got, err)
	}
	scheme := "http"
	create := func(label string) error {
		_, err := service.CreateTunnel(context.Background(), testRequest(true), CreateTunnelRequest{Name: "my-app", Subdomain: label,
			Origin: OriginRequest{Scheme: scheme, Address: "127.0.0.1:3000"}, MutationInput: MutationInput{IdempotencyKey: "op_create_1", RequestHash: testHash()}})
		return err
	}
	if err := create("my-app"); err != nil || repository.create.StableEndpoint != "https://"+host || !repository.create.ChosenAddress {
		t.Fatalf("created at %q (chosen %v), %v", repository.create.StableEndpoint, repository.create.ChosenAddress, err)
	}
	repository.createInputs, repository.createErr = nil, ErrEndpointConflict
	if err := create("my-app"); !errors.Is(err, ErrSubdomainTaken) || len(repository.createInputs) != 1 {
		t.Fatalf("taken: %v after %d attempts", err, len(repository.createInputs))
	}
	repository.createInputs = nil
	if err := create("www"); !errors.Is(err, ErrSubdomainReserved) || len(repository.createInputs) != 0 {
		t.Fatalf("reserved: %v", err)
	}
	scheme = "udp"
	if err := create("my-app"); !errors.Is(err, ErrAddressUnavailable) || len(repository.createInputs) != 0 {
		t.Fatalf("a port at a chosen name: %v", err)
	}
}
