//go:build darwin || linux || windows

package runtime

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/appidentity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
)

type ownerTestGate struct{}

func (ownerTestGate) HandleUpdateGate(context.Context, hostdproto.UpdateGateRequest) (hostdproto.UpdateGateResponse, error) {
	return hostdproto.UpdateGateResponse{}, nil
}

// hostd asks the worker for the SSH connections it bridges itself; only the owner capability may ask.
func TestOwnerReadsTheWorkersOpenSSHCount(t *testing.T) {
	mux := http.NewServeMux()
	host := &Host{handler: mux, updateGate: ownerTestGate{}}
	capability := bytes.Repeat([]byte{7}, 32)
	if err := host.BindOwnerUpdateGate(capability); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(mux)
	defer server.Close()
	listen := strings.TrimPrefix(server.URL, "http://")
	owner := &ProcessOwner{listen: listen, token: capability}
	if open, err := owner.OpenSSHStreams(context.Background()); err != nil || open != 0 {
		t.Fatalf("open SSH = %d, %v", open, err)
	}
	stranger := &ProcessOwner{listen: listen, token: bytes.Repeat([]byte{8}, 32)}
	if _, err := stranger.OpenSSHStreams(context.Background()); err == nil {
		t.Fatal("a caller without the owner capability read the count")
	}
}

// hostd asks the worker who an open connection to an app belongs to; only the owner capability may ask.
func TestOwnerAsksTheWorkerWhoIsConnecting(t *testing.T) {
	mux := http.NewServeMux()
	host := &Host{handler: mux, updateGate: ownerTestGate{}}
	capability := bytes.Repeat([]byte{7}, 32)
	if err := host.BindOwnerUpdateGate(capability); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(mux)
	defer server.Close()
	listen := strings.TrimPrefix(server.URL, "http://")
	ada := appidentity.Visitor{UserID: "usr_1", Email: "ada@example.test", Name: "Ada"}
	conn, err := appidentity.Dial(t.Context(), "tcp", ada, func() (net.Conn, error) { return net.Dial("tcp", listen) })
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	address := netip.MustParseAddrPort(conn.LocalAddr().String())
	owner := &ProcessOwner{listen: listen, token: capability}
	if who, err := owner.Whois(t.Context(), "tcp", address); err != nil || who != ada {
		t.Fatalf("Whois = %+v, %v", who, err)
	}
	stranger := &ProcessOwner{listen: listen, token: bytes.Repeat([]byte{8}, 32)}
	if who, err := stranger.Whois(t.Context(), "tcp", address); err == nil || who != (appidentity.Visitor{}) {
		t.Fatalf("a caller without the owner capability got %+v, %v", who, err)
	}
	_ = conn.Close()
	if who, err := owner.Whois(t.Context(), "tcp", address); err != nil || who != (appidentity.Visitor{}) {
		t.Fatalf("after the close: %+v, %v", who, err)
	}
}
