package devstack

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"regexp"

	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

// Node is one edge with a relay beside it, for everyone on the server.
type Node struct {
	Name, Region                string
	EndpointHost                string // what the server and the machines reach it at
	Address                     string // its address, when EndpointHost is a name
	Listen                      string // the address it listens on; empty: every address
	TunnelTCP, TunnelQUIC       int
	RelayTCP, RelayQUIC         int
	TunnelDomain, RuntimeDomain string
	ControlCA                   string // the authority of the server's certificate; empty: a public one
}

// Settings are the installation settings (helper/internal/selfhost Config) of the node.
func (n Node) Settings() ([]byte, error) {
	component := func(capability string, tcp, quic int) map[string]any {
		return map[string]any{"capability": capability, "tcp_port": tcp, "quic_port": quic, "region": n.Region, "failure_domain": cmp.Or(n.Address, n.Region)}
	}
	return json.Marshal(map[string]any{
		"name": n.Name, "endpoint_host": n.EndpointHost, "listen": net.JoinHostPort(n.Listen, fmt.Sprint(edgeports.Claim)),
		"components":    []map[string]any{component("tunnel", n.TunnelTCP, n.TunnelQUIC), component("relay", n.RelayTCP, n.RelayQUIC)},
		"tunnel_domain": n.TunnelDomain, "runtime_domain": n.RuntimeDomain,
		"browser_access": true, // pbh install's default: sign-ins and access keys
		"control_ca":     n.ControlCA,
	})
}

var joinToken = regexp.MustCompile(`PAPERBOAT_JOIN=(\S+)`)

// JoinLine asks for the install line of a new node as the admin panel does (Regions, Add node) and returns its token.
func JoinLine(ctx context.Context, admin *Browser, region, nodeID, name string) (string, error) {
	line, err := admin.Operate(ctx, http.MethodPost, "/v1/admin/selfhost/joins", region, map[string]any{"region": region, "node_id": nodeID, "name": name})
	if err != nil {
		return "", err
	}
	command, _ := line["command"].(string)
	token := joinToken.FindStringSubmatch(command)
	if token == nil {
		return "", errors.New("the install command carries no token")
	}
	return token[1], nil
}

// EndpointHost is the DNS name the server gives the node of token.
func EndpointHost(ctx context.Context, page *Browser, token string) (string, error) {
	target, err := page.Call(ctx, http.MethodPost, "/v1/selfhost/join", map[string]string{"token": token})
	if err != nil {
		return "", err
	}
	node, _ := target["node"].(map[string]any)
	host, _ := node["endpoint_host"].(string)
	if host == "" {
		return "", errors.New("the server gives the node no name")
	}
	return host, nil
}

// Join sends what pbh sends with the token: the address and the claim code the node wrote to claimFile.
func Join(ctx context.Context, page *Browser, token, claimFile string) error {
	raw, err := os.ReadFile(claimFile)
	if err != nil {
		return err
	}
	var claim struct{ Code, Address string }
	if err := json.Unmarshal(raw, &claim); err != nil {
		return fmt.Errorf("read %s: %w", claimFile, err)
	}
	_, err = page.Call(ctx, http.MethodPost, "/v1/selfhost/join", map[string]string{"token": token, "address": claim.Address, "code": claim.Code})
	return err
}

// NodeReady reports why the server's one node does not serve yet, or nil.
func NodeReady(ctx context.Context, admin *Browser) error {
	answer, err := admin.Call(ctx, http.MethodGet, "/v1/admin/selfhost/servers", nil)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		return err
	}
	var out struct {
		Items []struct{ Tunnels, Relay struct{ Ready bool } }
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	if len(out.Items) != 1 || !out.Items[0].Tunnels.Ready || !out.Items[0].Relay.Ready {
		return fmt.Errorf("the node is not ready: %.400s", raw)
	}
	return nil
}
