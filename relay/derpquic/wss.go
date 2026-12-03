package derpquic

import (
	"context"
	"net/http"
	"strings"
	"sync"

	"github.com/coder/websocket"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=websocket-conn-adapter
	"tailscale.com/net/wsconn"
)

const WSSSubprotocol = "paperboat-derp-v1"

// WSSHandler accepts the TCP reachability leg into the same authenticated
// routing, fencing, accounting, and drain owner used by DERP/QUIC.
func (s *Server) WSSHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || strings.ToLower(r.Header.Get("Upgrade")) != "websocket" || r.TLS == nil || len(r.TLS.PeerCertificates) != 1 {
			http.Error(w, "relay authorization required", http.StatusUnauthorized)
			return
		}
		s.mu.Lock()
		full := s.draining
		s.mu.Unlock()
		if full {
			s.deny(RefusedDraining)
			httpaccess.MarkReported(r.Context()) // a draining relay refuses on purpose
			http.Error(w, "relay unavailable", http.StatusServiceUnavailable)
			return
		}
		release, ok := s.admitPreGrant(r.RemoteAddr)
		if !ok {
			s.deny(RefusedAdmission)
			httpaccess.MarkReported(r.Context()) // the pre-admission limit sheds on purpose and is counted
			http.Error(w, "relay unavailable", http.StatusServiceUnavailable)
			return
		}
		defer release()
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{WSSSubprotocol}, CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			return
		}
		if c.Subprotocol() != WSSSubprotocol {
			_ = c.Close(websocket.StatusPolicyViolation, "relay protocol required")
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		c.SetReadLimit(MaxControl + 5)
		nc := wsconn.NetConn(ctx, c, websocket.MessageBinary, r.RemoteAddr)
		p := &peerConn{stream: nc, ctx: ctx, cancel: cancel, tlsState: *r.TLS, rate: newBudget(carrierBytesPerSecond), out: newSendQueue(), control: make(chan []byte, 8), preGrant: release}
		var closeOnce sync.Once
		p.closeFn = func(code uint64, reason string) {
			closeOnce.Do(func() {
				status := websocket.StatusNormalClosure
				if code != 0 {
					status = websocket.StatusCode(4000 + code)
				}
				go func() { _ = c.Close(status, reason); cancel() }()
			})
		}
		s.mu.Lock()
		if s.draining {
			s.mu.Unlock()
			p.close(ErrDraining.Code, "relay draining")
			return
		}
		s.wssConnections[p] = struct{}{}
		s.workers.Add(1)
		s.mu.Unlock()
		defer s.workers.Done()
		s.servePeer(p)
	})
}
