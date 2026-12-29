package tunnelv1

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
)

// A home proxy without pb, published as "home": one tunnel sends every name of a domain and the domain itself to it. The
// server knows its address, every answer says home:80, an edit keeps the service, and nobody types the address or another's service.
func TestRoutesOfAServiceOnPostgres(t *testing.T) {
	f := newTRK07PostgresFixture(t)
	ctx := context.Background()
	account, host := f.accounts[0], "mch_trk07_primary_"+f.suffix
	stranger, strangerHost := f.addAccount(t, "route-service")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	home, theirs := "pn_home_"+f.suffix, "pn_theirs_"+f.suffix
	exec(`INSERT INTO paperboat.machine_port_names(id,scope,name,machine_id,created_by,kind,target,ports,address) VALUES($1,'machine','home',$2,$3,'host','192.168.31.144','80,443','127.100.128.1')`, home, host, account)
	exec(`INSERT INTO paperboat.machine_port_names(id,scope,name,machine_id,created_by,kind,target,ports,address) VALUES($1,'machine','theirs',$2,$3,'host','192.168.31.9','80','127.100.128.1')`, theirs, strangerHost, stranger)
	domain := "home-" + strings.ReplaceAll(f.suffix, "_", "-") + ".example.test"
	testutil.VerifiedWorkspaceDomain(t, f.database.SQL(), account, "", domain)
	tunnel := f.createTunnel(t, account, host, "tun_home_"+f.suffix, "home-"+f.suffix).Tunnel.ID
	service, err := NewResourceService(f.repository, ResourceConfig{CursorKey: bytes.Repeat([]byte("p"), 32), Now: func() time.Time { return f.now }})
	if err != nil {
		t.Fatal(err)
	}
	request := testRequest(false)
	request.Actor.AccountID, request.Actor.ActorID = account, account
	sent := 0
	mutation := func(generation int64) ResourceMutationInput {
		sent++
		key := "home-" + strconv.Itoa(sent) + "-" + f.suffix
		return ResourceMutationInput{ExpectedGeneration: generation, IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key))}
	}
	create := func(name, match, hostname string, origin RouteOriginRequest) (RouteView, error) {
		made, err := service.CreateRoute(ctx, request, tunnel, RouteCreateRequest{Name: name, Protocol: "http", MatchType: match, Hostname: hostname, Origin: origin, Mutation: mutation(0)})
		return made.Route, err
	}
	at := func(id string, port int) RouteOriginRequest {
		return RouteOriginRequest{Scheme: "http", PreserveHost: true, Service: &ServiceTarget{ID: id, Port: port}}
	}
	stored := func(route string) (address, id string) {
		t.Helper()
		if err := f.database.SQL().QueryRowContext(ctx, `SELECT origin_address,coalesce(service_id,'') FROM paperboat.tunnel_routes WHERE id=$1`, route).Scan(&address, &id); err != nil {
			t.Fatal(err)
		}
		return address, id
	}

	wildcard, err := create("wildcard", "one_label_wildcard", "*."+domain, at(home, 80))
	if err != nil {
		t.Fatal(err)
	}
	apex, err := create("apex", "exact", domain, at(home, 80))
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []RouteView{wildcard, apex} {
		if address, id := stored(route.ID); address != "192.168.31.144:80" || id != home || route.Origin.Address != "home:80" || route.Origin.Service == nil || route.Origin.Service.Name != "home" || !route.Origin.PreserveHost {
			t.Fatalf("%s is stored at %s of %s and shown as %+v", route.Name, address, id, route.Origin)
		}
	}
	for name, test := range map[string]struct {
		origin RouteOriginRequest
		want   error
	}{
		"typed-address":     {RouteOriginRequest{Scheme: "http", Address: "192.168.31.144:80"}, ErrTargetElsewhere},
		"pb-address":        {RouteOriginRequest{Scheme: "http", Address: "127.100.128.1:80"}, ErrTargetPB},
		"shown-name":        {RouteOriginRequest{Scheme: "http", Address: "home:80"}, ErrTargetElsewhere},
		"another-machines":  {at(theirs, 80), tunnelstore.ErrServiceUnavailable},
		"unpublished-port":  {at(home, 22), tunnelstore.ErrServiceUnavailable},
		"port-out-of-range": {at(home, 0), ErrInvalidInput},
	} {
		if _, err := create(name, "exact", name+"."+domain, test.origin); !errors.Is(err, test.want) {
			t.Errorf("%s = %v, want %v", name, err, test.want)
		}
	}

	// An edit of the name alone keeps the service, also after the device moved; another target replaces it.
	exec(`UPDATE paperboat.machine_port_names SET target='192.168.31.145' WHERE id=$1`, home)
	patch := func(route RouteView, origin RouteOriginRequest) RouteView {
		t.Helper()
		name := route.Name + "x"
		changed, err := service.PatchRoute(ctx, request, tunnel, route.ID, RoutePatchRequest{Name: &name, Origin: &origin, Mutation: mutation(route.Generation)})
		if err != nil {
			t.Fatal(err)
		}
		return changed.Route
	}
	if err := f.repository.FollowServices(ctx, "follower"); err != nil {
		t.Fatal(err)
	}
	if apex, err = service.GetRoute(ctx, request, tunnel, apex.ID); err != nil {
		t.Fatal(err)
	}
	apex = patch(apex, at(home, 80))
	if address, id := stored(apex.ID); address != "192.168.31.145:80" || id != home {
		t.Fatalf("after an edit the route is at %s of %q", address, id)
	}
	apex = patch(apex, at(home, 443))
	if address, id := stored(apex.ID); address != "192.168.31.145:443" || id != home || apex.Origin.Address != "home:443" {
		t.Fatalf("another port is at %s of %q, shown %s", address, id, apex.Origin.Address)
	}
	apex = patch(apex, RouteOriginRequest{Scheme: "http", Address: "localhost:3000", PreserveHost: true})
	if address, id := stored(apex.ID); address != "localhost:3000" || id != "" || apex.Origin.Service != nil {
		t.Fatalf("a typed target is at %s of %q", address, id)
	}

	exec(`DELETE FROM paperboat.machine_port_names WHERE id=$1`, home)
	if gone, err := service.GetRoute(ctx, request, tunnel, wildcard.ID); err != nil || gone.Origin.Address != removedService+":80" {
		t.Fatalf("a removed service is shown as %+v, %v", gone.Origin, err)
	}
}
