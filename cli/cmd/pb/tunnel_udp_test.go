package main

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/spf13/cobra"
)

func udpCommandRoute(address string) api.TunnelRoute {
	route := validCommandRoute("route_udp_1", "app")
	route.Protocol, route.Origin = "udp", api.TunnelRouteOrigin{Scheme: "udp", Address: address}
	route.HostMatch = api.TunnelRouteHostMatch{Type: "managed_exact", Hostname: "123e4567-e89b-42d3-a456-426614174000.tunnels.example.test"}
	route.PublicTCPListenerID, route.PublicUDPPort = "listener_1", 24567
	return route
}

// Every way to name a UDP service makes the same public tunnel, and the output is the host name and port clients use.
func TestTunnelCreateUDP(t *testing.T) {
	for _, args := range [][]string{{"game", "--udp", "19132"}, {"game", "udp://127.0.0.1:19132"}, {"game", "--from", "udp://127.0.0.1:19132"}} {
		var sent api.TunnelCreateInput
		deps := tunnelCommandFixture(t, func(w http.ResponseWriter, r *http.Request) {
			tunnel := validCommandTunnel()
			tunnel.Name, tunnel.AccessMode, tunnel.StableEndpoint = "game", "public", udpAddress
			switch {
			case r.Method == http.MethodPost:
				if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
					t.Error(err)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": api.TunnelMutation{Tunnel: tunnel, Operation: validCommandOperation("tunnel", tunnel.ID), Changed: true}})
			case strings.HasSuffix(r.URL.Path, "/routes"):
				_ = json.NewEncoder(w).Encode(map[string]any{"data": api.TunnelRoutePage{Items: []api.TunnelRoute{udpCommandRoute("127.0.0.1:19132")}}})
			default:
				w.Header().Set("ETag", tunnel.ETag)
				_ = json.NewEncoder(w).Encode(map[string]any{"data": tunnel})
			}
		})
		command, out, notes := tunnelCobraCommandV1(), &strings.Builder{}, &strings.Builder{}
		command.SetOut(out)
		command.SetErr(notes)
		command.SetArgs(append([]string{"create"}, args...))
		if err := command.ExecuteContext(deps.context(t.Context())); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if sent.Origin.Scheme != "udp" || sent.Origin.Address != "127.0.0.1:19132" || sent.AccessMode != "public" || sent.Origin.AcknowledgeAbuseRisk {
			t.Fatalf("%v sent %+v", args, sent)
		}
		if want := "123e4567-e89b-42d3-a456-426614174000.tunnels.example.test:24567 (UDP) -> udp://127.0.0.1:19132"; !strings.Contains(out.String(), want) {
			t.Fatalf("%v printed %q", args, out)
		}
		if !strings.Contains(notes.String(), "open to everyone") {
			t.Fatalf("%v did not say who can send to it: %q", args, notes)
		}
	}
}

// --tcp and --udp together are one tunnel: one request, one address with both protocols, and a hostname of your own serves both.
func TestTunnelCreateTCPAndUDP(t *testing.T) {
	var sent api.TunnelCreateInput
	var bound []string
	deps := tunnelCommandFixture(t, func(w http.ResponseWriter, r *http.Request) {
		tunnel := validCommandTunnel()
		tunnel.Name, tunnel.AccessMode, tunnel.StableEndpoint = "game", "public", udpAddress
		tcp := udpCommandRoute("127.0.0.1:25565")
		tcp.ID, tcp.Name, tcp.Protocol, tcp.Origin.Scheme, tcp.PublicTCPPort, tcp.PublicUDPPort, tcp.ETag = "route_tcp_1", "default", "tcp", "tcp", 24567, 0, `"route:route_tcp_1:1"`
		switch {
		case strings.HasSuffix(r.URL.Path, "/domains"):
			var input api.TunnelDomainInput
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Error(err)
			}
			bound = append(bound, input.RouteID)
			domain := validCommandDomain("domain_"+input.RouteID, input.Hostname)
			domain.RouteID = input.RouteID
			domain.DNS.Target = "brave-blue-beacon-0421.tunnels.example.test"
			_ = json.NewEncoder(w).Encode(map[string]any{"data": api.TunnelDomainMutation{Domain: domain, Operation: validCommandOperation("domain_binding", domain.ID), Changed: true}})
		case r.Method == http.MethodPost:
			if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
				t.Error(err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": api.TunnelMutation{Tunnel: tunnel, Operation: validCommandOperation("tunnel", tunnel.ID), Changed: true}})
		case strings.HasSuffix(r.URL.Path, "/routes"):
			_ = json.NewEncoder(w).Encode(map[string]any{"data": api.TunnelRoutePage{Items: []api.TunnelRoute{udpCommandRoute("127.0.0.1:25565"), tcp}}})
		default:
			w.Header().Set("ETag", tunnel.ETag)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": tunnel})
		}
	})
	command, out := tunnelCobraCommandV1(), &strings.Builder{}
	command.SetOut(out)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"create", "game", "--tcp", "25565", "--udp", "25565", "--domain", "play.example.test"})
	if err := command.ExecuteContext(deps.context(t.Context())); err != nil {
		t.Fatal(err)
	}
	if sent.Origin.Scheme != "tcp" || sent.UDPOrigin == nil || sent.UDPOrigin.Address != "127.0.0.1:25565" || sent.AccessMode != "public" {
		t.Fatalf("sent %+v", sent)
	}
	if !slices.Equal(bound, []string{"route_tcp_1", "route_udp_1"}) {
		t.Fatalf("the hostname is bound to %v", bound)
	}
	for _, want := range []string{udpAddress + " (TCP and UDP) -> tcp://127.0.0.1:25565", "Also at: play.example.test:24567"} {
		if strings.Count(out.String(), want) != 1 {
			t.Errorf("%q is not there once in:\n%s", want, out)
		}
	}
	if strings.Contains(out.String(), "CNAME") { // the domain's own records lead a port there too
		t.Errorf("a DNS record is asked for in:\n%s", out)
	}
}

const udpAddress = "123e4567-e89b-42d3-a456-426614174000.tunnels.example.test:24567"

// A UDP tunnel is reached at a host and port: list, show and --json print that, and nothing offers to open it.
func TestUDPTunnelAddressIsHostAndPort(t *testing.T) {
	deps := tunnelCommandFixture(t, func(w http.ResponseWriter, r *http.Request) {
		tunnel := validCommandTunnel()
		tunnel.AccessMode, tunnel.StableEndpoint = "public", udpAddress
		if strings.HasSuffix(r.URL.Path, "/tunnels") {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": api.TunnelPage{Items: []api.Tunnel{tunnel}, Total: 1}})
			return
		}
		w.Header().Set("ETag", tunnel.ETag)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": tunnel})
	})
	for _, args := range [][]string{{"list"}, {"list", "--json"}, {"show", "tun_1"}, {"show", "tun_1", "--json"}} {
		command, out := tunnelCobraCommandV1(), &strings.Builder{}
		command.SetOut(out)
		command.SetErr(io.Discard)
		command.SetArgs(args)
		if err := command.ExecuteContext(deps.context(t.Context())); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if !strings.Contains(out.String(), udpAddress) || strings.Contains(out.String(), "https://") {
			t.Errorf("%v printed %q", args, out)
		}
	}
	if ids := itemIDs(linkItems(shareLink{kind: "tunnel", url: udpAddress})); slices.Contains(ids, "open") || !slices.Contains(ids, "copy") {
		t.Errorf("the link menu offers %v", ids)
	}
}

// A route whose region is gone has a port but no host: the list says so instead of printing ":24567".
func TestRouteListSaysWhenAPortHasNoAddress(t *testing.T) {
	route := udpCommandRoute("127.0.0.1:9000")
	route.HostMatch.Hostname = ""
	deps := tunnelCommandFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": api.TunnelRoutePage{Items: []api.TunnelRoute{route}}})
	})
	command, out := tunnelCobraCommandV1(), &strings.Builder{}
	command.SetOut(out)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"route", "list", "tun_1"})
	if err := command.ExecuteContext(deps.context(t.Context())); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "\tNo address (port 24567)\t") {
		t.Fatalf("printed %q", out)
	}
}

// A service that is often abused is shared only after a yes: without a terminal the refusal says why and names --yes.
func TestAbusedUDPServiceNeedsAConfirmation(t *testing.T) {
	var sent []api.TunnelRouteInput
	deps := tunnelCommandFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			tunnel := validCommandTunnel()
			tunnel.AccessMode = "public"
			w.Header().Set("ETag", tunnel.ETag)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": tunnel})
			return
		}
		var input api.TunnelRouteInput
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
		}
		sent = append(sent, input)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": api.TunnelRouteMutation{Route: udpCommandRoute(input.Origin.Address), Operation: validCommandOperation("route", "route_udp_1"), Changed: true}})
	})
	run := func(args ...string) (string, error) {
		command, stderr := tunnelCobraCommandV1(), &strings.Builder{}
		command.SetIn(strings.NewReader(""))
		command.SetOut(io.Discard)
		command.SetErr(stderr)
		command.SetArgs(args)
		err := command.ExecuteContext(deps.context(t.Context()))
		return stderr.String(), err
	}
	add := []string{"route", "add", "tun_1", "--name", "app", "--to", "udp://127.0.0.1:11211"}
	for _, args := range [][]string{add, {"create", "cache", "--udp", "11211"}} {
		if text, err := run(args...); err == nil || !strings.Contains(text, "usually Memcached") || !strings.Contains(text, "flood other people") || !strings.Contains(text, "--yes") {
			t.Fatalf("%v: err %v, text %q", args, err, text)
		}
	}
	if len(sent) != 0 {
		t.Fatalf("an unconfirmed service reached the server: %+v", sent)
	}
	if _, err := run(append(add, "--yes", "--proxy-protocol", "first")...); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || !sent[0].Origin.AcknowledgeAbuseRisk || sent[0].Protocol != "udp" || sent[0].HostMatch.Type != "managed_exact" || sent[0].ProxyProtocol != "first" {
		t.Fatalf("sent %+v", sent)
	}
}

func TestUDPTunnelMistakesAreRefusedBeforeTheServerSeesThem(t *testing.T) {
	deps := defaultTunnelDependencies()
	deps.client = func(*cobra.Command) (*api.Client, error) {
		t.Fatal("reached the network")
		return nil, nil
	}
	for name, args := range map[string][]string{
		"a private UDP tunnel":    {"create", "game", "--udp", "19132", "--private"},
		"a UDP and a TCP port":    {"create", "game", "--udp", "19132", "--port", "3000"},
		"a port out of range":     {"create", "game", "--udp", "70000"},
		"a tcp origin":            {"route", "add", "tun_1", "--name", "a", "--protocol", "udp", "--to", "tcp://127.0.0.1:1"},
		"a udp origin over http":  {"route", "add", "tun_1", "--name", "a", "--protocol", "http", "--to", "udp://127.0.0.1:19132"},
		"proxy protocol on http":  {"route", "add", "tun_1", "--name", "a", "--to", "http://127.0.0.1:1", "--proxy-protocol", "first"},
		"an unknown proxy header": {"route", "add", "tun_1", "--name", "a", "--to", "udp://127.0.0.1:19132", "--proxy-protocol", "v1"},
	} {
		command := tunnelCobraCommandV1()
		command.SetOut(io.Discard)
		command.SetErr(io.Discard)
		command.SetArgs(args)
		if err := command.ExecuteContext(deps.context(t.Context())); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestShareScreenOffersUDP(t *testing.T) {
	for value, want := range map[string]string{"19132": "app:19132 udp:udp://127.0.0.1:19132", "udp://127.0.0.1:19132": "udp:udp://127.0.0.1:19132", "http://127.0.0.1:3000": "app:http://127.0.0.1:3000"} {
		var ids []string
		for _, row := range shareTypedRows(value) {
			ids = append(ids, row.ID)
		}
		if got := strings.Join(ids, " "); got != want {
			t.Errorf("%s: %s, want %s", value, got, want)
		}
	}
}
