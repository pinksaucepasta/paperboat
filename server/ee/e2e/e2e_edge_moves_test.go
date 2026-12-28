package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// TestE2EEdgeMoves runs a workspace's own edge and relay on a server of its own (a container) whose public IP address changes, as a
// home connection's does. Nobody does anything: the name of its region leads to the new one, the machine behind the tunnel finds the edge again, a visitor
// reaches the tunnel at the new address on the same port, and two machines with no direct path reach each other through the relay again.
func TestE2EEdgeMoves(t *testing.T) {
	const machine, other, own = "e2e-a", "e2e-b", "e2e-own-edge"
	e := startE2E(t, []string{machine, other})
	database, err := db.Open(config.Database{Driver: "postgres", DSN: os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	api := e.apiOf(&mxAuth{session: e2eSession, csrf: e2eCSRF})
	e.step("the workspace's own server starts", func() error { return e.startOwnNode(own) })
	const domain = "e2e-home.example.net"
	var address, port string
	e.step("its owner adds it, with a domain, and uses it for tunnels", func() error {
		if address, _, err = e.addOwnNode(api, own); err != nil {
			return err
		}
		if _, err = e.readyDomain(database, "usr_e2e", "home", domain); err != nil {
			return err
		}
		return waitFor(2*time.Minute, func() error {
			data, err := api(http.MethodGet, "/v1/selfhost/installations", nil)
			if err != nil {
				return err
			}
			ids := map[any]any{}
			list, _ := data["installations"].([]any)
			for _, item := range list {
				if node, _ := item.(map[string]any); node["ready"] == true {
					ids[node["capability"]] = node["installation_id"]
				}
			}
			if len(ids) != 2 {
				return fmt.Errorf("its edge and relay are not ready: %v", list)
			}
			for capability, body := range map[string]map[string]any{
				"tunnel": {"mode": "self-hosted-only", "installation_ids": []any{ids["tunnel"]}},
				"relay":  {"mode": "self-hosted-only"},
			} {
				if _, err = api(http.MethodPut, "/v1/selfhost/pools/"+capability, body); err != nil {
					return err
				}
			}
			return nil
		})
	})
	// shown is the address a new TCP tunnel gets.
	shown := func(want string) error {
		return waitFor(4*time.Minute, func() error {
			data, err := api(http.MethodGet, "/v1/regions/own", nil)
			if err == nil && data["default_hostname"] != want {
				err = fmt.Errorf("tunnels are at %v, want %s: %v", data["default_hostname"], want, data)
			}
			return err
		})
	}
	// leads is where the name of its region leads.
	leads := func(want string) error {
		return waitFor(4*time.Minute, func() error {
			var to string
			err := database.SQL().QueryRowContext(t.Context(), `SELECT coalesce(min(desired_addresses::text),'') FROM paperboat.edge_dns_publications
 WHERE owner_id='tunnel_region:'||paperboat.tunnel_region_label_v1('account','usr_e2e','home',true)`).Scan(&to)
			if err == nil && !strings.Contains(to, `"`+want+`"`) {
				err = fmt.Errorf("the region's name leads to %s, want %s", to, want)
			}
			return err
		})
	}
	relayed := func() error {
		return waitFor(4*time.Minute, func() error { return e.pbWant("relay-ok", machine, "exec", other, "--", "echo", "relay-ok") })
	}
	// visit reads the machine's page through the tunnel, over a new connection.
	visit := func() error {
		return waitFor(4*time.Minute, func() error {
			client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
			response, err := client.Get("http://" + net.JoinHostPort(address, port) + "/")
			if err != nil {
				return err
			}
			defer response.Body.Close()
			if body, err := io.ReadAll(response.Body); err != nil || string(body) != "at home" {
				return fmt.Errorf("the tunnel answered %q (%v)", body, err)
			}
			return nil
		})
	}
	e.step("its region has a name, which leads to it", func() error { return errors.Join(shown("home."+domain), leads(address)) })
	e.step("the machines have no direct path", e.blockDirect)
	e.step("they reach each other through its relay", relayed)
	e.step("a TCP tunnel to "+machine, func() error {
		if err := e.serveMarker(machine, "8081", "at home"); err != nil {
			return err
		}
		out, err := e.createPublication(machine, []string{"tunnel", "create", "e2e-home", "--tcp", "8081", "--json"})
		if err != nil {
			return err
		}
		var made struct {
			Route struct {
				Port int `json:"public_tcp_port"`
			}
		}
		if err := json.Unmarshal([]byte(out), &made); err != nil || made.Route.Port == 0 {
			return fmt.Errorf("pb tunnel create --tcp printed no public port (%v): %s", err, lastBytes(out, 400))
		}
		port = strconv.Itoa(made.Route.Port)
		return nil
	})
	e.step("a visitor reaches it", visit)

	e.step("the server's IP address changes", func() error {
		ip := net.ParseIP(address).To4()
		if ip == nil {
			return fmt.Errorf("the own server is at %s", address)
		}
		ip[2] = 200 // docker gives out a /16 from its start
		_, err := e.docker(own, "bash", "-ec", `old=$(ip -4 -o address show dev eth0 | awk '{print $4}'); via=$(ip route show default | awk '{print $3}')
ip address del "$old" dev eth0; ip address add "`+ip.String()+`/${old#*/}" dev eth0; ip route add default via "$via"`)
		address = ip.String()
		return err
	})
	e.step("the name leads to the new address", func() error { return errors.Join(shown("home."+domain), leads(address)) })
	e.step("a visitor reaches the same port at the new address", visit)
	e.step("the machines reach each other through the relay again", relayed)
	e.step("the relay is dialed at its new address", func() error {
		var at string
		if err := database.SQL().QueryRowContext(t.Context(), `SELECT coalesce(host(n.public_ingress_ipv4),'') FROM paperboat.control_tunnel_nodes n JOIN paperboat.selfhost_installations i ON i.node_id=n.id
 WHERE i.capability='relay' AND i.scope_kind='account'`).Scan(&at); err != nil || at != address {
			return fmt.Errorf("its relay is at %q (%v), want %s", at, err, address)
		}
		return nil
	})
}

type e2eAPI func(method, path string, body any) (map[string]any, error)

func (e *e2eCore) apiOf(account *mxAuth) e2eAPI {
	return func(method, path string, body any) (map[string]any, error) {
		raw, _ := json.Marshal(body)
		status, data, err := e.apiAs(account, method, path, string(raw))
		if err == nil && status >= 300 {
			err = fmt.Errorf("%s %s: status %d", method, path, status)
		}
		return data, err
	}
}

// readyDomain gives account hostname as a verified domain with the record of its own region, as it is once its owner's records are at the
// DNS provider and were checked: example.net itself has none. It returns the domain's id.
func (e *e2eCore) readyDomain(database *db.DB, account, region, hostname string) (string, error) {
	domain := testutil.VerifiedWorkspaceDomain(e.t, database.SQL(), account, "", hostname)
	return domain, waitFor(2*time.Minute, func() error {
		done, err := database.SQL().ExecContext(e.t.Context(), `UPDATE paperboat.workspace_domains w SET dns_last_checked_at=now(),dns_next_check_at=now()+interval '1 day',
 observed_records=jsonb_build_array($3::text||'.'||w.hostname||' CNAME '||p.hostname) FROM paperboat.edge_dns_publications p
 WHERE w.id=$1 AND p.owner_id='tunnel_region:'||paperboat.tunnel_region_label_v1('account',$2,$3,true)`, domain, account, region)
		if err != nil {
			return err
		}
		if n, _ := done.RowsAffected(); n != 1 {
			return errors.New("the name of region " + region + " is not published yet")
		}
		return nil
	})
}

// startOwnNode runs a node of region home, not added to any account yet, in a container called own.
func (e *e2eCore) startOwnNode(own string) error {
	e.t.Cleanup(func() {
		if e.t.Failed() {
			out, _ := e.run(20*time.Second, "docker", "logs", "--tail", "80", e.ctr(own))
			e.t.Logf("--- the own edge\n%s", out)
		}
		_, _ = e.run(time.Minute, "docker", "rm", "-f", e.ctr(own))
	})
	config, _ := json.Marshal(map[string]any{
		"name": own, "endpoint_host": "@ip@", "listen": "0.0.0.0:7277",
		"components": []map[string]any{
			{"capability": "tunnel", "tcp_port": 7272, "quic_port": 7273, "region": "home", "failure_domain": "home"},
			{"capability": "relay", "tcp_port": 7274, "quic_port": 7275, "region": "home", "failure_domain": "home"},
		},
		"tunnel_domain": "public.example.test", "runtime_domain": "runtime.example.test",
		"control_ca": "/e2e/ca.pem",
	})
	_, err := e.run(time.Minute, "docker", "run", "-d", "--name", e.ctr(own), "--hostname", own, "--cap-add", "NET_ADMIN", "--add-host", e.host+":"+e.gateway,
		"-v", e.work+":/e2e:ro", "-e", "CONFIG="+string(config), "-e", "PAPERBOAT_E2E_SELFHOST_DIR=/var/lib/own-edge", "-e", "PAPERBOAT_E2E_SELFHOST_BINARIES=/e2e/bin",
		"paperboat-e2e-machine", "bash", "-c", `ip=$(hostname -I | cut -d' ' -f1)
export PAPERBOAT_E2E_SELFHOST_CONFIG="${CONFIG//@ip@/$ip}"
exec /e2e/selfhost-node.test -test.run '^TestE2ESelfhostNode$' -test.v -test.timeout 60m`)
	return err
}

// addOwnNode adds the node in own to the account of api with an install line, and returns its address and its server id.
func (e *e2eCore) addOwnNode(api e2eAPI, own string) (address, server string, err error) {
	var claim struct{ Code, Address string }
	if err = waitFor(time.Minute, func() error {
		raw, err := e.docker(own, "cat", "/var/lib/own-edge/claim.json")
		if err != nil {
			return err
		}
		return json.Unmarshal([]byte(raw), &claim)
	}); err != nil {
		return "", "", err
	}
	if address, _, err = net.SplitHostPort(claim.Address); err != nil {
		return "", "", err
	}
	if _, err = api(http.MethodPost, "/v1/selfhost/regions", map[string]any{"id": "home", "name": "Home"}); err != nil {
		return "", "", err
	}
	join, err := api(http.MethodPost, "/v1/selfhost/joins", map[string]any{"region": "home", "node_id": "1", "name": own})
	if err != nil {
		return "", "", err
	}
	line, _ := join["command"].(string)
	_, line, _ = strings.Cut(line, "PAPERBOAT_JOIN=")
	token, _, _ := strings.Cut(line, " ")
	if _, err = api(http.MethodPost, "/v1/selfhost/join", map[string]any{"token": token, "address": claim.Address, "code": claim.Code}); err != nil {
		return "", "", err
	}
	id, _ := join["join_id"].(string)
	if join, err = api(http.MethodGet, "/v1/selfhost/joins/"+id, nil); err != nil {
		return "", "", err
	}
	server, _ = join["server_id"].(string)
	return address, server, nil
}
