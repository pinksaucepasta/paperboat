package tunnelv1

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
)

// gatedTunnelRepository answers the Free plan's browser gate like SQLRepository.ViewFacts.
type gatedTunnelRepository struct {
	*fakeTunnelRepository
	gated map[string]bool
}

func (g gatedTunnelRepository) ViewFacts(_ context.Context, _, ids []string) (ViewFacts, error) {
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = g.gated[id]
	}
	return ViewFacts{NavigationGated: out, AccessRules: map[string]bool{"tun_priv": true}}, nil
}

// A public tunnel the plan test gates reads as signin_required_free with the Billing page, on read and list; any
// other reads as its access mode (the console and pb show the real state, not "Anyone with the address").
func TestTunnelViewsCarryTheEffectiveAccess(t *testing.T) {
	planlimits.Configure(config.Default().Billing.Limits, "https://console.example.test/billing")
	t.Cleanup(func() { planlimits.Configure(config.Default().Billing.Limits, "") })
	fake := &fakeTunnelRepository{
		tunnel: dbsqlc.Tunnel{ID: "tun_free", AccountID: "acct_1", AccessMode: AccessPublic},
		list:   []dbsqlc.Tunnel{{ID: "tun_free", AccountID: "acct_1", AccessMode: AccessPublic}, {ID: "tun_pro", AccountID: "acct_1", AccessMode: AccessPublic}, {ID: "tun_priv", AccountID: "acct_1", AccessMode: AccessPrivate}},
	}
	builder, err := NewEndpointBuilder("https://tunnels.example.test")
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewService(gatedTunnelRepository{fake, map[string]bool{"tun_free": true}}, Config{EndpointBuilder: builder, CursorKey: bytes.Repeat([]byte{7}, 32), Now: func() time.Time { return testNow }, NewID: sequentialID()})
	if err != nil {
		t.Fatal(err)
	}
	got, err := service.GetTunnel(context.Background(), testRequest(false), "tun_free")
	if err != nil || got.EffectiveAccess != "signin_required_free" || got.UpgradeURL != "https://console.example.test/billing" {
		t.Fatalf("GetTunnel = %q %q, %v", got.EffectiveAccess, got.UpgradeURL, err)
	}
	page, err := service.ListTunnels(context.Background(), testRequest(false), "", 10)
	if err != nil || len(page.Items) != 3 {
		t.Fatalf("ListTunnels = %+v, %v", page, err)
	}
	want := map[string]string{"tun_free": "signin_required_free", "tun_pro": "public", "tun_priv": "private"}
	for _, item := range page.Items {
		if item.EffectiveAccess != want[item.ID] || (item.UpgradeURL != "") != (item.ID == "tun_free") || item.OpenToAccessRules != (item.ID == "tun_priv") {
			t.Fatalf("%s = %q %q, open to access rules %v", item.ID, item.EffectiveAccess, item.UpgradeURL, item.OpenToAccessRules)
		}
	}
}

type attachedTunnelRepository struct{ *fakeTunnelRepository }

func (attachedTunnelRepository) ViewFacts(_ context.Context, _, ids []string) (ViewFacts, error) {
	return ViewFacts{AttachedTeams: map[string][]string{ids[0]: {"team_a"}}}, nil
}

// The teams a tunnel is attached to are its owner's to see: nobody it is shared with reads them.
func TestOnlyTheOwnerReadsTheAttachedTeams(t *testing.T) {
	builder, err := NewEndpointBuilder("https://tunnels.example.test")
	if err != nil {
		t.Fatal(err)
	}
	for owner, want := range map[string]int{"acct_1": 1, "acct_other": 0} {
		fake := &fakeTunnelRepository{tunnel: dbsqlc.Tunnel{ID: "tun_1", AccountID: owner, AccessMode: AccessPrivate}, managementOwner: owner}
		service, err := NewService(attachedTunnelRepository{fake}, Config{EndpointBuilder: builder, CursorKey: bytes.Repeat([]byte{7}, 32), Now: func() time.Time { return testNow }, NewID: sequentialID()})
		if err != nil {
			t.Fatal(err)
		}
		got, err := service.GetTunnel(context.Background(), testRequest(false), "tun_1")
		if err != nil || len(got.AttachedTeamIDs) != want {
			t.Fatalf("owner %s: attached teams = %v, %v, want %d", owner, got.AttachedTeamIDs, err, want)
		}
	}
}
