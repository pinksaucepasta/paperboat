package datacarrier

import (
	"context"
	"errors"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

var (
	// ErrAccessStreamKind is returned before application bytes are exposed when
	// a host attempts to use the client-initiated access seam for a public or
	// unsupported stream kind.
	ErrAccessStreamKind = errors.New("invalid private access stream kind")
	// ErrAccessStreamIdentity is distinct from a route denial so callers can
	// treat a stale/replaced carrier as unavailable without exposing route
	// existence.
	ErrAccessStreamIdentity      = errors.New("private access stream identity mismatch")
	ErrBrowserTerminalOutputKind = errors.New("invalid browser terminal output stream kind")
)

const (
	// AccessStreamHTTPS carries a bounded private HTTP/CONNECT envelope followed
	// by opaque full-duplex bytes.
	AccessStreamHTTPS = connectorprotocol.PrivateAccessHTTP
	// AccessStreamTCP carries a bounded private raw-TCP envelope followed by
	// opaque full-duplex bytes. It never uses the temporary tunnel HTTP preface.
	AccessStreamTCP = connectorprotocol.PrivateAccessTCP
	// BrowserTerminalOutputStream carries length-prefixed opaque ciphertext
	// records from the authenticated runtime host to the edge fanout hub.
	BrowserTerminalOutputStream = connectorprotocol.BrowserTerminalOutput
)

// AcceptBrowserTerminalOutputStream accepts one host-initiated terminal output
// stream on an authenticated carrier. The normal carrier authorizer validates
// the exact admitted route and carrier identity before the returned bytes are
// exposed. RequestID is the terminal session ID; the caller owns the stream.
func (s *Server) AcceptBrowserTerminalOutputStream(ctx context.Context) (*Stream, StreamOpen, error) {
	stream, open, err := s.acceptDataStream(ctx, true)
	if err != nil {
		return nil, StreamOpen{}, err
	}
	if open.Kind != BrowserTerminalOutputStream {
		_ = stream.Close()
		return nil, StreamOpen{}, ErrBrowserTerminalOutputKind
	}
	return stream, open, nil
}

// AcceptAccessStream accepts a host-initiated access request on an authenticated carrier. It checks only
// the carrier identity and stream kind: route authorization is done by edgehttp's
// PrivateAccessStreamBridge, so a carrier connection is never taken as route permission.
// The returned stream owns one carrier permit and must be closed by the bridge. ctx bounds only the accept
// and preface read.
func (s *Server) AcceptAccessStream(ctx context.Context) (*Stream, StreamOpen, error) {
	stream, open, err := s.acceptDataStream(ctx, false)
	if err != nil {
		return nil, StreamOpen{}, err
	}
	if open.Kind != AccessStreamHTTPS && open.Kind != AccessStreamTCP {
		_ = stream.Close()
		return nil, StreamOpen{}, ErrAccessStreamKind
	}
	return stream, open, nil
}
