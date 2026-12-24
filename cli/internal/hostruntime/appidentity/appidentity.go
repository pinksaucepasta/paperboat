// Package appidentity tells an app on this machine who is connecting to it over private access: in headers on HTTP
// requests and, for everything else, by the connection's address (pb whois). It does what tailscale serve's
// Tailscale-User-* headers and tailscale whois do (tailscale ipn/ipnlocal/serve.go, addTailscaleIdentityHeaders).
package appidentity

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// Visitor is who a connection was admitted for. The zero value is nobody Paperboat can name.
type Visitor struct {
	UserID string `json:"user_id,omitempty"`
	Email  string `json:"email,omitempty"`
	Name   string `json:"name,omitempty"`
	// Token names the API token or recipe that connects. There is no person then, so the other fields are empty.
	Token string `json:"token,omitempty"`
}

// FromClaims reads the visitor from a signed token its caller has already verified, or took from a hop that did: the
// credential a private stream was admitted with, or the visitor assertion the edge sets. It verifies nothing itself.
func FromClaims(token string) Visitor {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return Visitor{}
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Subject   string `json:"sub"`
		Email     string `json:"email"`
		Name      string `json:"name"`
		TokenName string `json:"token_name"`
	}
	if err != nil || json.Unmarshal(payload, &claims) != nil {
		return Visitor{}
	}
	if claims.TokenName != "" {
		return Visitor{Token: claims.TokenName}
	}
	return Visitor{UserID: claims.Subject, Email: claims.Email, Name: claims.Name}
}

type visitorKey struct{}

// WithVisitor and FromContext carry the visitor of an admitted stream to the code that opens its connection to the app.
func WithVisitor(ctx context.Context, who Visitor) context.Context {
	return context.WithValue(ctx, visitorKey{}, who)
}

func FromContext(ctx context.Context) Visitor {
	who, _ := ctx.Value(visitorKey{}).(Visitor)
	return who
}

// Set names the visitor in a request's headers. A value outside printable ASCII is encoded as RFC 2047 says, as
// tailscale serve does. The caller drops what the other side sent first (Strip).
func (v Visitor) Set(header http.Header) {
	for name, value := range map[string]string{"Paperboat-User-Id": v.UserID, "Paperboat-User-Email": v.Email, "Paperboat-User-Name": v.Name, "Paperboat-Token-Name": v.Token} {
		if value != "" {
			header.Set(name, mime.QEncoding.Encode("utf-8", value))
		}
	}
}

// Strip drops every Paperboat-* header the other side sent, however it is spelled.
func Strip(header http.Header) {
	for name := range header {
		if connectorprotocol.ReservedHeader(name) {
			delete(header, name)
		}
	}
}

// live holds the visitor of every open connection to an app, by network and the address the app sees it come from.
var live = struct {
	sync.Mutex
	visitors map[string]Visitor
}{visitors: map[string]Visitor{}}

func liveKey(network string, address netip.AddrPort) string {
	return network + " " + netip.AddrPortFrom(address.Addr().Unmap(), address.Port()).String()
}

// Lookup returns who the open connection from address to an app on this machine belongs to. network is tcp or udp.
func Lookup(network string, address netip.AddrPort) (Visitor, bool) {
	live.Lock()
	defer live.Unlock()
	who, ok := live.visitors[liveKey(network, address)]
	return who, ok
}

// Dial connects to an app for who and answers Lookup until the connection is closed. The end of ctx closes it.
func Dial(ctx context.Context, network string, who Visitor, dial func() (net.Conn, error)) (net.Conn, error) {
	for range 3 {
		raw, err := dial()
		if err != nil {
			return nil, err
		}
		address, err := netip.ParseAddrPort(raw.LocalAddr().String())
		if who == (Visitor{}) || err != nil {
			stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
			return &conn{Conn: raw, reader: raw, closed: func() { stop() }}, nil
		}
		key := liveKey(network, address)
		live.Lock()
		_, taken := live.visitors[key]
		if !taken {
			live.visitors[key] = who
		}
		live.Unlock()
		if !taken {
			stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
			return &conn{Conn: raw, reader: raw, closed: sync.OnceFunc(func() {
				stop()
				live.Lock()
				defer live.Unlock()
				delete(live.visitors, key)
			})}, nil
		}
		// The system gave this address to a connection to another app too. Lookup must name one visitor, so this one is
		// held while the next dial gets another address.
		defer raw.Close()
	}
	return nil, errors.New("no address of its own for the connection to the app")
}
