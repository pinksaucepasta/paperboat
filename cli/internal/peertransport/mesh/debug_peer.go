package mesh

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=magicsock-endpoint-history-argument
	"tailscale.com/tailcfg"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-peer-key-type
	"tailscale.com/types/key"
)

// DebugPeerPath is failure-time evidence for one peer's path: magicsock's own debug page (every endpoint's addresses,
// bestAddr, pongs and relay paths with their times) and the peer's endpoint change history (each bestAddr change, with
// when and from/to). It only reads state, so a test calls it after a failure without changing the timing it diagnoses.
// Prior art: tailscaled's /debug/magicsock page (wgengine/magicsock/debughttp.go) and GetEndpointChanges.
func (s *Server) DebugPeerPath(peer key.NodePublic) string {
	if s == nil || s.lb == nil {
		return "no engine"
	}
	mc, ok := s.lb.sys.MagicSock.GetOK()
	if !ok || mc == nil {
		return "no magicsock"
	}
	var out strings.Builder
	changes, err := mc.GetEndpointChanges((&tailcfg.Node{Key: peer}).View())
	fmt.Fprintf(&out, "endpoint changes for %s (err=%v):\n", peer.ShortString(), err)
	for _, change := range changes {
		fmt.Fprintf(&out, "  %s %s from=%v to=%v\n", change.When.Format("15:04:05.000"), change.What, change.From, change.To)
	}
	page := &debugPage{header: http.Header{}}
	mc.ServeHTTPDebug(page, &http.Request{Method: http.MethodGet})
	out.WriteString("magicsock state:\n")
	out.WriteString(page.body.String())
	return out.String()
}

// debugPage collects ServeHTTPDebug's output without net/http/httptest in production code.
type debugPage struct {
	header http.Header
	body   bytes.Buffer
}

func (p *debugPage) Header() http.Header         { return p.header }
func (p *debugPage) Write(b []byte) (int, error) { return p.body.Write(b) }
func (p *debugPage) WriteHeader(int)             {}
