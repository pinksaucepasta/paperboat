package app

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// companyResolver answers from the fake company's records, as its name servers do.
type companyResolver struct{ company *testutil.FakeCloudflare }

func (r companyResolver) LookupHost(_ context.Context, host string) ([]string, error) {
	_, parent, _ := strings.Cut(host, ".")
	for _, name := range []string{host, "*." + parent} {
		var found []string
		for _, value := range r.company.Values(name) {
			if address, ok := strings.CutPrefix(value, "A "); ok {
				found = append(found, address)
			}
		}
		if found != nil {
			return found, nil
		}
	}
	return nil, &net.DNSError{Name: host, IsNotFound: true}
}

func (companyResolver) LookupTXT(context.Context, string) ([]string, error) { return nil, nil }

// A domain and the key of its DNS company are all an installation needs: the server makes, moves and removes every address record,
// and leaves those of the owner alone.
func TestTheDNSKeyIsAllTheRecordsNeed(t *testing.T) {
	f := newWildcardFixture(t)
	ctx := t.Context()
	domain := "d" + f.stamp + ".example.test"
	env := map[string]string{"PAPERBOAT_DOMAIN": domain, "PAPERBOAT_CERTIFICATES_ENABLED": "true", "PAPERBOAT_CERTIFICATES_DNS_PROVIDER": "cloudflare", "PAPERBOAT_CERTIFICATES_DNS_SETTINGS": `{"api_token":"test-token"}`}
	cfg, err := config.Load(ctx, config.LoadOptions{LookupEnv: func(name string) (string, bool) { value, ok := env[name]; return value, ok }})
	if err != nil {
		t.Fatal(err)
	}
	company := testutil.NewFakeCloudflare()
	records, err := tunnelcert.NewDNSRecords(tunnelcert.DNSRecordsConfig{Company: cfg.Certificates.DNSProvider, Settings: map[string]string{"api_token": "test-token"}, Database: f.store,
		Bases: []string{cfg.Tunnel.BaseDomain, cfg.RuntimeBaseDomain, infrastructureDomain(cfg)}, Resolver: companyResolver{company}, HTTPClient: &http.Client{Transport: company},
		NameServers: func(_ context.Context, name string) ([]*net.NS, error) {
			if name == "example.test." {
				return []*net.NS{{Host: "ada.ns.cloudflare.com."}}, nil
			}
			return nil, &net.DNSError{IsNotFound: true}
		}})
	if err != nil {
		t.Fatal(err)
	}
	publisher, err := tunnelcert.NewAddressReconciler(f.store, records, companyResolver{company})
	if err != nil {
		t.Fatal(err)
	}
	names, wildcards := newNodeNames(f.store, cfg, publisher), newEdgeWildcards(f.store, cfg, publisher)
	if names == nil || wildcards == nil {
		t.Fatal("a DNS key alone does not make the server write records")
	}
	t.Cleanup(func() {
		f.exec(`DELETE FROM paperboat.edge_dns_publications WHERE hostname LIKE '%.'||$1`, domain)
		f.exec(`DELETE FROM paperboat.dns_records WHERE name LIKE '%.'||$1`, domain)
	})
	owners := map[string][]string{"www." + domain: {"A 198.51.100.9"}, "api." + domain: {"TXT owner=me"}, domain: {"TXT v=spf1 -all"}}
	for name, values := range owners {
		kind, value, _ := strings.Cut(values[0], " ")
		company.Put(kind, name, value)
	}
	// want waits until the names have exactly these addresses; "" is none.
	want := func(what string, addresses map[string]string) {
		t.Helper()
		began := time.Now()
		defer func() { t.Logf("%s: %v", what, time.Since(began).Round(time.Millisecond)) }()
		var failed []string
		for end := time.Now().Add(40 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			syncErr := names.Sync(ctx)
			if err := wildcards.Sync(ctx); err != nil && !tunnelcert.WaitingForDNS(err) {
				syncErr = err
			}
			failed = nil
			for name, address := range addresses {
				values := []string{}
				for _, one := range strings.Fields(address) {
					values = append(values, "A "+one)
				}
				got := slices.DeleteFunc(company.Values(name+"."+domain), func(v string) bool { return strings.HasPrefix(v, "TXT ") })
				slices.Sort(got)
				if !slices.Equal(got, values) {
					failed = append(failed, name+": "+strings.Join(got, ", ")+", want "+address)
				}
			}
			if failed == nil {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("%s: %s (%v)", what, strings.Join(failed, "; "), syncErr)
			}
		}
		for name, values := range owners {
			if got := company.Values(name); !slices.Contains(got, values[0]) {
				t.Fatalf("%s: the owner's record of %s is %v", what, name, got)
			}
		}
	}

	machine := func(address string, parts ...string) string {
		public, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		id := installation.IDOf(public)
		f.exec(`INSERT INTO paperboat.installation_machines(machine_id,name,parts,public_key,address) VALUES($1,'rack',$2,$3,$4)`, id, parts, []byte(public), address)
		t.Cleanup(func() { f.exec(`DELETE FROM paperboat.installation_machines WHERE machine_id=$1`, id) })
		return id
	}
	// node is an added node as its claim stores it, healthy: in region, called region-<name>.
	node := func(name, region, address string) (server string) {
		f.exec(`INSERT INTO paperboat.operator_regions(id,display_name,enabled) VALUES($1,$1,true)`, region)
		t.Cleanup(func() { f.exec(`DELETE FROM paperboat.operator_regions WHERE id=$1`, region) })
		host := names.NodeName(region + "-" + name)
		server = "srv_" + name + f.stamp
		f.exec(`INSERT INTO paperboat.selfhost_servers(server_id,scope_kind,scope_id,slug,name,region,address) VALUES($1,'global','global',$2,$2,$3,$4)`, server, region+"-"+name, region, address)
		t.Cleanup(func() { f.exec(`DELETE FROM paperboat.selfhost_servers WHERE server_id=$1`, server) })
		id := f.node(name, address, "", region, "endpoint_host='"+host+"',last_heartbeat_at=now()+interval '10 minutes'")
		f.exec(`UPDATE paperboat.selfhost_installations SET server_id=$2,endpoint_addresses=ARRAY[$3] WHERE node_id=$1`, id, server, address)
		return server
	}
	home, away := "home"+f.stamp[len(f.stamp)-6:], "away"+f.stamp[len(f.stamp)-6:]
	const first, second, moved = "93.184.216.41", "93.184.216.42", "93.184.216.43"
	pages := machine(first, "server", "console", "admin", "storage", "node")
	node("one", home, first)
	want("one machine", map[string]string{"api": first, "app": first, "admin": first, "s3": first, "*.tunnel": first, "*.runtime": first, home + "-one": first, home + ".tunnel": first, "*.local": "127.100.0.1"})

	added := node("two", away, second)
	want("a node on another machine", map[string]string{away + "-two": second, away + ".tunnel": second, "*.tunnel": first + " " + second, "*.runtime": first + " " + second, "api": first, home + "-one": first})

	f.exec(`UPDATE paperboat.installation_machines SET address=$2 WHERE machine_id=$1`, pages, moved)
	want("the first machine has another address", map[string]string{"api": moved, "app": moved, "admin": moved, "s3": moved})

	names.LocalDomain = "home." + domain
	want("another local-access domain", map[string]string{"*.local": "", "*.home": "127.100.0.1"})
	names.LocalDomain = ""
	want("the shared local-access domain", map[string]string{"*.home": ""})

	operator := "opr_" + f.stamp
	f.exec(`INSERT INTO paperboat.operator_accounts(id,email,password_hash,role) VALUES($1,$1||'@example.test','x','admin')`, operator)
	t.Cleanup(func() { f.exec(`DELETE FROM paperboat.operator_accounts WHERE id=$1`, operator) })
	service := selfhost.New(f.store, strings.Repeat("k", 32))
	f.exec(`UPDATE paperboat.operator_regions SET enabled=false WHERE id=$1`, away) // the last node of an open region stays
	if err = service.RemoveServer(ctx, operator, selfhost.Scope{}, added, true); err != nil {
		t.Fatal(err)
	}
	f.exec(`DELETE FROM paperboat.operator_regions WHERE id=$1`, away)
	want("the second node and its region are removed", map[string]string{away + "-two": "", away + ".tunnel": "", "*.tunnel": first, "*.runtime": first, home + "-one": first, home + ".tunnel": first})
}
