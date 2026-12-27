package e2e

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// nodeUser is one account on the shared node, with what only it has there.
type nodeUser struct {
	account, machine, domain string
	region                   string // where it has the node; the two call it differently
	auth                     *mxAuth
	api                      e2eAPI
	tcp, udp                 int
}

func (u *nodeUser) web() string { return "app." + u.domain }

// TestE2ETwoAccountsOneNode runs one own node that two accounts use at the same time, in a region of each one's own: each has its own domain, region address and
// certificate, and a web, a TCP and a UDP tunnel, visited over real connections. When the account that added the node removes it, the
// other one's go on.
func TestE2ETwoAccountsOneNode(t *testing.T) {
	const own = "e2e-shared-node"
	bob := &nodeUser{account: "usr_e2e", machine: "e2e-a", domain: "a-domain.example.net", region: "home"}
	lisa := &nodeUser{account: "usr_e2e2", machine: "e2e-d", domain: "b-domain.example.net", region: "cabin"}
	both := []*nodeUser{bob, lisa}
	e := startE2E(t, []string{bob.machine, lisa.machine})
	bob.auth, lisa.auth = &mxAuth{session: e2eSession, csrf: e2eCSRF}, &mxAuth{session: e2eSession + "-2", csrf: e2eCSRF + "-2"}
	bob.api, lisa.api = e.apiOf(bob.auth), e.apiOf(lisa.auth)
	database, err := db.Open(config.Database{Driver: "postgres", DSN: os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	exec := func(query string, args ...any) error {
		_, err := database.SQL().ExecContext(t.Context(), query, args...)
		return err
	}

	var address, server string
	e.step("one account adds the node", func() error {
		// As for the first account (TestE2EServe): on Free a public link is open to its people only.
		if err := exec(`INSERT INTO paperboat.billing_workspace_grants(id,workspace_id,kind,amount,reason,created_by) VALUES('grant_e2e2_open','personal:usr_e2e2','public_browser',1,'e2e','e2e')`); err != nil {
			return err
		}
		if err := e.startOwnNode(own); err != nil {
			return err
		}
		address, server, err = e.addOwnNode(bob.api, own)
		return err
	})
	e.step("the other one adds it with a code", func() error {
		// Bob's own name for it, and when he added it: neither may reach Lisa by any answer.
		for _, table := range []string{"selfhost_servers", "selfhost_installations"} {
			if err := exec(`UPDATE paperboat.`+table+` SET created_at=$2::timestamptz WHERE server_id=$1`, server, bobsDay); err != nil {
				return err
			}
		}
		if _, err := bob.api(http.MethodPatch, "/v1/selfhost/servers/"+server, map[string]any{"name": bobsName}); err != nil {
			return err
		}
		made, err := bob.api(http.MethodPost, "/v1/selfhost/servers/"+server+"/share-code", nil)
		if err != nil {
			return err
		}
		if _, err = lisa.api(http.MethodPost, "/v1/selfhost/regions", map[string]any{"name": "Cabin", "id": lisa.region}); err != nil {
			return err
		}
		added, err := lisa.api(http.MethodPost, "/v1/selfhost/shared-servers", map[string]any{"code": made["code"], "region": lisa.region, "node_id": "1", "name": "Cabin 1"})
		if err == nil && (added["region"] != lisa.region || added["id"] != "cabin-1" || added["name"] != "Cabin 1") {
			err = fmt.Errorf("it has the node as %v, %v, in %v", added["name"], added["id"], added["region"])
		}
		return err
	})
	e.step("nothing the other one reads has the first one's name for it", func() error { return e.namedForEach(bob, lisa, server) })
	e.step("the node was reached from outside", func() error {
		return waitFor(2*time.Minute, func() error {
			var reached bool
			err := database.SQL().QueryRowContext(t.Context(), `SELECT coalesce(bool_and(n.public_ingress_verified_at IS NOT NULL),false) FROM paperboat.selfhost_installations i
 JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id WHERE i.server_id=$1 AND i.capability='tunnel'`, server).Scan(&reached)
			if err == nil && !reached {
				err = errors.New("its public address is not verified")
			}
			return err
		})
	})
	for _, u := range both {
		e.step(u.account+" uses its region, under its own domain", func() error {
			if err := waitFor(2*time.Minute, func() error {
				_, err := u.api(http.MethodPut, "/v1/edges/pair", map[string]any{"kind": "self_hosted", "primary_region": u.region})
				return err
			}); err != nil {
				return err
			}
			// The domain as it is once its owner's records are at the DNS provider and were checked: example.net itself has none.
			domain := testutil.VerifiedWorkspaceDomain(t, database.SQL(), u.account, "", u.domain)
			if err := exec(`UPDATE paperboat.workspace_domains SET dns_last_checked_at=now(),dns_next_check_at=now()+interval '1 day',
 observed_records=jsonb_build_array($3::text||'.'||hostname||' CNAME '||paperboat.tunnel_region_label_v1('account',$2,$3,true)||'.public.example.test') WHERE id=$1`, domain, u.account, u.region); err != nil {
				return err
			}
			if err := waitFor(2*time.Minute, func() error {
				var state, failure string
				err := database.SQL().QueryRowContext(t.Context(), `SELECT certificate_state,coalesce(certificate_failure_code,'') FROM paperboat.workspace_domains WHERE id=$1`, domain).Scan(&state, &failure)
				if err == nil && state != "ready" {
					err = fmt.Errorf("the certificate of %s is %s %s", u.domain, state, failure)
				}
				return err
			}); err != nil {
				return err
			}
			return waitFor(2*time.Minute, func() error {
				data, err := u.api(http.MethodGet, "/v1/regions/own", nil)
				if want := u.region + "." + u.domain; err == nil && data["default_hostname"] != want {
					err = fmt.Errorf("its tunnels are at %v, want %s", data["default_hostname"], want)
				}
				return err
			})
		})
		e.step(u.account+" has a web, a TCP and a UDP tunnel", func() error { return e.publishOnNode(u) })
	}
	for _, u := range both {
		e.step("all three tunnels of "+u.account+" answer", func() error { return e.visitOnNode(address, u) })
	}
	e.step("both answer at the same moment", func() error {
		results := make(chan error, 8*len(both))
		for range 8 {
			for _, u := range both {
				go func() { results <- e.visitOnNode(address, u) }()
			}
		}
		var failed error
		for range cap(results) {
			failed = errors.Join(failed, <-results)
		}
		return failed
	})
	e.step("each one's usage is its own traffic alone", func() error { return e.usageForEach(address, bob, lisa) })
	e.step("nor after both used it", func() error { return e.namedForEach(bob, lisa, server) })
	e.step("each has its own certificate, and its own numbers", func() error {
		if bob.tcp == lisa.tcp || bob.udp == lisa.udp {
			return fmt.Errorf("one number for two tunnels: TCP %d %d, UDP %d %d", bob.tcp, lisa.tcp, bob.udp, lisa.udp)
		}
		for i, u := range both {
			leaf, err := e.certificateOf(address, u.web())
			if err != nil {
				return err
			}
			if leaf.VerifyHostname(both[1-i].web()) == nil {
				return fmt.Errorf("the certificate of %s is good for %s: %v", u.web(), both[1-i].web(), leaf.DNSNames)
			}
		}
		return nil
	})
	e.step("whoever added the node removes it", func() error {
		_, err := bob.api(http.MethodDelete, "/v1/selfhost/servers/"+server, nil)
		return err
	})
	e.step("the other one goes on at once, on the same numbers", func() error { return e.visitOnce(address, lisa) })
	e.step("the tunnels of "+bob.account+" leave the node", func() error {
		return waitFor(3*time.Minute, func() error {
			for name, visit := range e.visitsOnNode(address, bob) {
				if visit() == nil {
					return fmt.Errorf("its %s tunnel still answers on the node", name)
				}
			}
			return nil
		})
	})
	e.step("and nothing of the other one changed", func() error { return e.visitOnce(address, lisa) })
}

const bobsName, bobsDay = "Bobs cellar box", "2020-01-02"

// usageForEach sends about 9.6 MB through Bob's UDP tunnel: his usage shows it, Lisa's on the same node only her own few hundred KB.
func (e *e2eCore) usageForEach(address string, bob, lisa *nodeUser) error {
	sizes := make([]int, 4000)
	for i := range sizes {
		sizes[i] = 1200
	}
	if err := echoed(net.Dialer{}, net.JoinHostPort(address, strconv.Itoa(bob.udp)), sizes...); err != nil {
		return err
	}
	of := func(u *nodeUser) (int64, error) {
		status, raw, err := e.rawAs(u.auth, http.MethodGet, usagePath(), "")
		var out struct {
			Data struct {
				Totals struct {
					Upload   int64 `json:"upload_bytes"`
					Download int64 `json:"download_bytes"`
				}
			}
		}
		if err == nil && status != http.StatusOK {
			err = fmt.Errorf("usage of %s: status %d", u.account, status)
		}
		if err == nil {
			err = json.Unmarshal(raw, &out)
		}
		return out.Data.Totals.Upload + out.Data.Totals.Download, err
	}
	if err := waitFor(3*time.Minute, func() error {
		his, err := of(bob)
		if err == nil && his < 8<<20 {
			err = fmt.Errorf("the usage of %s is %d bytes so far", bob.account, his)
		}
		return err
	}); err != nil {
		return err
	}
	hers, err := of(lisa)
	if err == nil && (hers == 0 || hers > 2<<20) {
		err = fmt.Errorf("the usage of %s is %d bytes, want only its own traffic", lisa.account, hers)
	}
	return err
}

func usagePath() string {
	now := time.Now().UTC()
	return "/v1/usage?start=" + now.Add(-time.Hour).Format(time.RFC3339) + "&end=" + now.Format(time.RFC3339)
}

// namedForEach reads what each account can read about the node, over the API and with pb. Lisa never reads Bob's name for it, his
// region or node ID, when he added it, or anything of his; nor he hers.
func (e *e2eCore) namedForEach(bob, lisa *nodeUser, server string) error {
	for _, side := range []struct {
		u    *nodeUser
		own  string
		none []string
	}{
		{lisa, "Cabin 1", []string{bobsName, bobsDay, `"home"`, `"home-1"`, bob.account + `"`, bob.domain, bob.machine}},
		{bob, bobsName, []string{"Cabin 1", `"cabin"`, `"cabin-1"`, lisa.account, lisa.domain, lisa.machine}},
	} {
		u := side.u
		read := map[string]string{}
		for _, path := range []string{"/v1/selfhost/servers", "/v1/selfhost/servers/" + server, "/v1/selfhost/installations", "/v1/selfhost/regions", "/v1/regions/own", "/v1/activity", "/v1/announcements", usagePath()} {
			status, raw, err := e.rawAs(u.auth, http.MethodGet, path, "")
			if err != nil || status != http.StatusOK {
				return fmt.Errorf("%s reads %s: status %d %v", u.account, path, status, err)
			}
			read[path] = string(raw)
		}
		for _, args := range [][]string{{"relay", "list", "--json"}, {"tunnel", "list", "--json"}, {"doctor", "--json"}} {
			out, err := e.pbBound(2*time.Minute, u.machine, args...)
			if err != nil && (args[0] != "doctor" || out == "") { // doctor exits non-zero for a finding; what it printed counts
				return fmt.Errorf("pb %v of %s: %w", args, u.account, err)
			}
			read["pb "+args[0]] = out
		}
		if !strings.Contains(read["/v1/selfhost/servers"], side.own) {
			return fmt.Errorf("%s does not read its own name %q: %s", u.account, side.own, read["/v1/selfhost/servers"])
		}
		// What the whole node carries is told to nobody who has it, only to the admin panel.
		for from, answer := range read {
			for _, load := range []string{`"capacity`, `"load`, `"bandwidth`, `"connections`, `"accounts`} {
				if strings.HasPrefix(from, "/v1/selfhost/") || from == "pb relay" {
					if strings.Contains(answer, load) {
						return fmt.Errorf("%s reads %s in %s: %s", u.account, load, from, answer)
					}
				}
			}
			for _, other := range side.none {
				if strings.Contains(answer, other) {
					return fmt.Errorf("%s reads %q in %s: %s", u.account, other, from, answer)
				}
			}
		}
	}
	return nil
}

// publishOnNode serves a page and an echo on u's machine and publishes the page as a web and a TCP tunnel and the echo as a UDP one.
func (e *e2eCore) publishOnNode(u *nodeUser) error {
	if err := e.serveMarker(u.machine, "8081", u.account+" is here"); err != nil {
		return err
	}
	if _, err := e.run(time.Minute, "docker", "exec", "-d", "-u", "pbt", e.ctr(u.machine), "python3", "-c", e2eUDPEcho); err != nil {
		return err
	}
	create := func(name string, args ...string) (tcp, udp int, err error) {
		out, err := e.createPublication(u.machine, append([]string{"tunnel", "create", name, "--json"}, args...))
		if err != nil {
			return 0, 0, err
		}
		var made struct {
			Route struct {
				TCP int `json:"public_tcp_port"`
				UDP int `json:"public_udp_port"`
			}
		}
		err = json.Unmarshal([]byte(out), &made)
		return made.Route.TCP, made.Route.UDP, err
	}
	if _, _, err := create("e2e-web", "--port", "8081", "--domain", u.web()); err != nil {
		return err
	}
	var err error
	if u.tcp, _, err = create("e2e-tcp", "--tcp", "8081"); err != nil {
		return err
	}
	if _, u.udp, err = create("e2e-udp", "--udp", "8083"); err != nil {
		return err
	}
	if u.tcp == 0 || u.udp == 0 {
		return fmt.Errorf("pb tunnel create printed no public port: TCP %d, UDP %d", u.tcp, u.udp)
	}
	return nil
}

// visitsOnNode is one visit to each of u's tunnels on the node at address, over new connections.
func (e *e2eCore) visitsOnNode(address string, u *nodeUser) map[string]func() error {
	marker := u.account + " is here"
	return map[string]func() error{
		"web": func() error { return e.getOnce(address, "443", "https://"+u.web()+"/", marker) },
		"TCP": func() error {
			return e.getOnce(address, strconv.Itoa(u.tcp), "http://"+u.region+"."+u.domain+"/", marker)
		},
		"UDP": func() error {
			return echoed(net.Dialer{}, net.JoinHostPort(address, strconv.Itoa(u.udp)), 16, 1200)
		},
	}
}

func (e *e2eCore) visitOnce(address string, u *nodeUser) error {
	for name, visit := range e.visitsOnNode(address, u) {
		if err := visit(); err != nil {
			return fmt.Errorf("the %s tunnel of %s: %w", name, u.account, err)
		}
	}
	return nil
}

func (e *e2eCore) visitOnNode(address string, u *nodeUser) error {
	return waitFor(4*time.Minute, func() error { return e.visitOnce(address, u) })
}

// getOnce gets url from the edge at address and port and wants marker as the whole page.
func (e *e2eCore) getOnce(address, port, url, marker string) error {
	client, err := e.clientTrusting(filepath.Join(e.work, "pebble-roots.pem"), func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(address, port))
	})
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	response, err := client.Get(url)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4096))
	if err != nil || response.StatusCode != http.StatusOK || string(body) != marker {
		return fmt.Errorf("GET %s: %s %q (%v), want %q", url, response.Status, lastBytes(string(body), 200), err, marker)
	}
	return nil
}

// certificateOf is the certificate the edge at address shows for hostname.
func (e *e2eCore) certificateOf(address, hostname string) (*x509.Certificate, error) {
	raw, err := os.ReadFile(filepath.Join(e.work, "pebble-roots.pem"))
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(raw)
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", net.JoinHostPort(address, "443"), &tls.Config{RootCAs: roots, ServerName: hostname, MinVersion: tls.VersionTLS12})
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	return conn.ConnectionState().PeerCertificates[0], nil
}
