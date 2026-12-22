package selfhost

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/base64url/base64urltest"
)

func TestPublicIngressAddressBoundary(t *testing.T) {
	for _, text := range []string{"127.0.0.1", "10.1.2.3", "100.64.0.1", "169.254.169.254", "192.0.2.1", "198.18.0.1", "224.0.0.1", "240.0.0.1", "::1", "fc00::1", "fe80::1", "::ffff:127.0.0.1", "2001:db8::1", "64:ff9b::a00:1", "2002:a00:1::1"} {
		if publicIngressIP(netip.MustParseAddr(text)) {
			t.Fatalf("non-public probe address accepted: %s", text)
		}
	}
	for _, text := range []string{"8.8.8.8", "2606:4700:4700::1111"} {
		if !publicIngressIP(netip.MustParseAddr(text)) {
			t.Fatalf("public address rejected: %s", text)
		}
	}
}

// pinnedProbe runs probeIngress against server with the pinned-identity transport VerifyIngress uses, minus the
// fixed port 443.
func pinnedProbe(t *testing.T, serverURL string, pin []byte) error {
	t.Helper()
	address := strings.TrimPrefix(strings.TrimPrefix(serverURL, "https://"), "http://")
	_, _, err := probeIngress(t.Context(), "127.0.0.1", "node_a", "secret", func(netip.Addr) bool { return true }, func(netip.Addr) *http.Transport {
		return PinnedTransport(pin, address)
	})
	return err
}

func challengeHandler(node, credential string) http.Handler {
	return spelledChallengeHandler(node, credential, func(proof string) string { return proof })
}

// spelledChallengeHandler answers with the proof as spell writes it.
func spelledChallengeHandler(node, credential string, spell func(string) string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		challenge := r.URL.Query().Get("challenge")
		mac := hmac.New(sha256.New, []byte(credential))
		mac.Write([]byte("paperboat-installation/v1\n" + node + "\n" + challenge))
		_ = json.NewEncoder(w).Encode(map[string]string{"node_id": node, "challenge": challenge, "proof": spell(base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))})
	})
}

// A node proof has exactly one accepted spelling: the same HMAC with a flipped unused trailing bit or a CR/LF in its
// base64url is refused.
func TestIngressProbeRefusesNonCanonicalProofSpellings(t *testing.T) {
	for i := range 2 {
		server := httptest.NewUnstartedServer(spelledChallengeHandler("node_a", "secret", func(proof string) string {
			variants := base64urltest.NonCanonical(proof)
			if len(variants) != 2 {
				t.Errorf("proof %q has no unused trailing bits", proof)
			}
			return variants[i]
		}))
		server.EnableHTTP2 = false
		server.StartTLS()
		t.Cleanup(server.Close)
		spki := sha256.Sum256(server.Certificate().RawSubjectPublicKeyInfo)
		if err := pinnedProbe(t, server.URL, spki[:]); err == nil {
			t.Fatalf("non-canonical proof spelling %d was accepted", i)
		}
	}
}

// Every node (global or customer) serves its enrolled (self-signed) identity and no publicly trusted certificate: the probe
// accepts exactly that identity, and fails closed on any other certificate or on plain HTTP.
func TestPinnedIngressProbeAcceptsOnlyTheEnrolledIdentity(t *testing.T) {
	server := httptest.NewUnstartedServer(challengeHandler("node_a", "secret"))
	server.EnableHTTP2 = false
	server.StartTLS()
	t.Cleanup(server.Close)
	spki := sha256.Sum256(server.Certificate().RawSubjectPublicKeyInfo)
	if err := pinnedProbe(t, server.URL, spki[:]); err != nil {
		t.Fatalf("enrolled identity without a public certificate was refused: %v", err)
	}
	wrong := sha256.Sum256([]byte("another identity"))
	if err := pinnedProbe(t, server.URL, wrong[:]); err == nil {
		t.Fatal("a certificate that is not the enrolled identity was accepted")
	}
	plain := httptest.NewServer(challengeHandler("node_a", "secret"))
	t.Cleanup(plain.Close)
	if err := pinnedProbe(t, plain.URL, spki[:]); err == nil {
		t.Fatal("plain HTTP was accepted")
	}
	wrongCredential := httptest.NewUnstartedServer(challengeHandler("node_a", "other credential"))
	wrongCredential.StartTLS()
	t.Cleanup(wrongCredential.Close)
	pin := sha256.Sum256(wrongCredential.Certificate().RawSubjectPublicKeyInfo)
	if err := pinnedProbe(t, wrongCredential.URL, pin[:]); !errors.Is(err, ErrIngress) {
		t.Fatalf("right identity with the wrong node proof was not refused: %v", err)
	}
}

func TestPinnedIngressTransportDialsPort443OfTheProbedAddress(t *testing.T) {
	transport := pinnedIngressTransport(make([]byte, 32), netip.MustParseAddr("203.0.113.9"))
	conn, err := transport.DialContext(t.Context(), "tcp", "ignored.example.test:1")
	if conn != nil {
		conn.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "203.0.113.9:443") {
		t.Fatalf("pinned ingress transport did not target 203.0.113.9:443: %v", err)
	}
}

// A managed edge whose IPv6 address does not answer is verified on IPv4 alone; with a dead IPv4 it is not verified.
func TestManagedIngressLeavesOutADeadIPv6Address(t *testing.T) {
	server := httptest.NewServer(challengeHandler("node_a", "secret"))
	defer server.Close()
	v4, v6 := netip.MustParseAddr("93.184.216.35"), netip.MustParseAddr("2606:4700::41")
	probe := func(dead netip.Addr, optionalIPv6 bool) (any, any, error) {
		return probeAddresses(t.Context(), "edge.example.test", []netip.Addr{v6, v4}, "node_a", "secret", optionalIPv6, publicIngressIP, func(ip netip.Addr) *http.Transport {
			dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
				if ip == dead {
					return nil, errors.New("no route to host")
				}
				return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
			}
			return &http.Transport{DialTLSContext: dial}
		})
	}
	if got4, got6, err := probe(netip.Addr{}, true); err != nil || got4 != v4.String() || got6 != v6.String() {
		t.Fatalf("both answer: %v %v %v", got4, got6, err)
	}
	if got4, got6, err := probe(v6, true); err != nil || got4 != v4.String() || got6 != nil {
		t.Fatalf("dead IPv6: %v %v %v", got4, got6, err)
	}
	if _, _, err := probe(v4, true); !errors.Is(err, ErrIngress) {
		t.Fatalf("dead IPv4: %v", err)
	}
	if _, _, err := probe(v6, false); !errors.Is(err, ErrIngress) {
		t.Fatalf("a self-hosted edge with a dead address: %v", err)
	}
}
