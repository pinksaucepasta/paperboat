package server

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/admission"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"

	"github.com/pinksaucepasta/paperboat/cli/internal/bandwidth"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/cli/internal/neterr"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
)

// markFlowDenied turns an admitted stream's flow into a denied one (a variable so tests can watch it).
var markFlowDenied = bandwidth.MarkDenied

// A private TCP stream's first byte is 0 once the target is connected. A refusal sends one non-zero byte naming its
// flow-log reason instead (the client refuses any non-zero byte, as it refuses a closed stream), so a carrier that
// bridged the stream to a worker can log the refusal on the stream it metered (ObservePrivateTCPRefusal).
var privateTCPRefusals = []string{1: native.DenyScope, 2: native.DenyUnavailable, 3: native.DenyHeaderInvalid, 4: native.DenyDeadlinePassed}

// ErrPrivateTargetDenied is a target name that leads to an address a deny rule closes to this user.
var ErrPrivateTargetDenied = errors.New("an access rule blocks this private target")

// ErrPrivateTargetBlocked is a target address this machine's safety check refuses to dial.
var ErrPrivateTargetBlocked = errors.New("private target address refused by this machine's safety check")

// privateTCPTargetFailure names a failed target dial. ObservePrivateTCPRefusal ignores these replies.
func privateTCPTargetFailure(err error) nativeprivate.TargetFailure {
	var timeout interface{ Timeout() bool }
	switch {
	case errors.Is(err, ErrPrivateTargetDenied):
		return nativeprivate.TargetDenied
	case errors.Is(err, ErrPrivateTargetBlocked) || errors.Is(err, ErrNativePrivateBinding):
		return nativeprivate.TargetBlocked
	case neterr.Refused(err):
		return nativeprivate.TargetRefused
	case neterr.Unreachable(err):
		return nativeprivate.TargetUnreachable
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout():
		return nativeprivate.TargetTimeout
	}
	return nativeprivate.TargetUnreachable
}

// refusePrivateTCP logs a refused private TCP stream and tells the other end why, in one byte.
func refusePrivateTCP(client net.Conn, reason string) {
	markFlowDenied(client, reason)
	for code, known := range privateTCPRefusals {
		if known == reason && code != 0 {
			replyPrivateTCP(client, byte(code))
		}
	}
}

// replyPrivateTCP writes the one reply byte, bounded: a peer that never reads must not hold it.
func replyPrivateTCP(client net.Conn, code byte) {
	if client.SetWriteDeadline(time.Now().Add(time.Second)) == nil {
		_, _ = client.Write([]byte{code})
	}
}

// ObservePrivateTCPRefusal calls refused with the flow-log reason when a worker's private TCP stream starts with a
// refusal byte; the byte is still forwarded to the client.
func ObservePrivateTCPRefusal(remote net.Conn, refused func(reason string)) net.Conn {
	return &privateTCPRefusalConn{Conn: remote, refused: refused}
}

type privateTCPRefusalConn struct {
	net.Conn
	refused func(string)
	seen    bool // only the bridge's one reader goroutine reads
}

func (c *privateTCPRefusalConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 && !c.seen {
		c.seen = true
		if code := int(p[0]); code > 0 && code < len(privateTCPRefusals) {
			c.refused(privateTCPRefusals[code])
		}
	}
	return n, err
}

func (c *privateTCPRefusalConn) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return c.Conn.Close()
}

// NativePrivateTCPCurrent admits one stream on binding now and watches its authority until ctx
// ends; callers pass a context that ends with the stream, so no watch outlives it.
type NativePrivateTCPCurrent func(context.Context, nativeprivate.Binding) (time.Time, <-chan struct{}, error)
type NativePrivateTCPDial func(context.Context, string, string) (net.Conn, error)

// ServeNativePrivateTCP checks host-owned current state immediately before
// dialing the exact signed loopback target, then closes both directions when
// access is revoked or the connection disconnects.
func ServeNativePrivateTCP(ctx context.Context, header streamauth.Header, client net.Conn, current NativePrivateTCPCurrent, dial NativePrivateTCPDial) error {
	if dial == nil || header.Consumer != "private_tcp" {
		return ErrNativePrivateBinding
	}
	return serveNativePrivate(ctx, header, client, "tcp", current, func(ctx context.Context, lease *admission.Lease, binding nativeprivate.Binding) (func() error, error) {
		origin, err := dial(ctx, "tcp", binding.TargetAddress)
		if err != nil {
			return nil, err
		}
		stopOrigin := lease.Bind(origin)
		return func() error {
			defer origin.Close()
			defer stopOrigin()
			return bridgeNativePrivateTCP(client, origin)
		}, nil
	})
}

// serveNativePrivate admits one private stream, opens its target and serves it until access is revoked, its credential
// ends or one side closes. open returns what serves the stream once the client knows its target is open.
func serveNativePrivate(ctx context.Context, header streamauth.Header, client net.Conn, protocol string, current NativePrivateTCPCurrent, open func(context.Context, *admission.Lease, nativeprivate.Binding) (func() error, error)) error {
	if ctx == nil || client == nil || current == nil {
		return ErrNativePrivateBinding
	}
	binding, err := nativeprivate.Decode([]byte(header.Target), serverclock.Now().UTC())
	if err != nil || binding.Protocol != protocol || binding.TargetScheme != protocol {
		reason := native.DenyHeaderInvalid
		if errors.Is(err, nativeprivate.ErrExpired) {
			reason = native.DenyDeadlinePassed
		}
		refusePrivateTCP(client, reason)
		recordNativeAdmissionFailure("private_binding", cmp.Or(err, nativeprivate.ErrInvalid))
		return ErrNativePrivateBinding
	}
	ctx, endStream := context.WithCancel(ctx)
	defer endStream() // ends current's authority watch with this stream
	validUntil, revoked, err := current(ctx, binding)
	if err != nil {
		if expectedNativePrivateBindingFailure(err) {
			refusePrivateTCP(client, native.DenyScope)
		} else if !expectedNativePrivateTermination(err) {
			refusePrivateTCP(client, native.DenyUnavailable) // the route is not ready here
		}
		return classifyNativePrivateFailure("peer_authority", "peer_authority_failed", err)
	}
	if !validUntil.After(serverclock.Now().UTC()) {
		refusePrivateTCP(client, native.DenyDeadlinePassed)
		recordNativeAdmissionFailure("private_access", errNativePrivateAccessExpired)
		return ErrNativePrivateBinding
	}
	if binding.ExpiresAt.Before(validUntil) {
		validUntil = binding.ExpiresAt
	}
	lease, err := admission.Admit(ctx, validUntil, revoked)
	if err != nil {
		return classifyNativePrivateFailure("peer_authority", "peer_authority_failed", err)
	}
	defer lease.Close()
	deadlineCtx := lease.Context()
	stopClient := lease.Bind(client)
	defer stopClient()
	select {
	case <-revoked:
		return ErrNativePrivateBinding
	default:
	}
	if err := deadlineCtx.Err(); err != nil {
		return classifyNativePrivateFailure("peer_authority", "peer_authority_failed", err)
	}
	serve, err := open(deadlineCtx, lease, binding)
	if err != nil {
		replyPrivateTCP(client, byte(privateTCPTargetFailure(err)))
		return classifyNativePrivateFailure("target_connect", "native_private_failed", err)
	}
	if _, err = client.Write([]byte{0}); err != nil {
		lease.Close()
		_ = client.Close()
		return errors.Join(classifyNativePrivateFailure("stream_open", "native_private_failed", err), serve())
	}
	return classifyNativePrivateFailure("delivery", "native_private_failed", serve())
}

func bridgeNativePrivateTCP(left, right net.Conn) error {
	results := make(chan error, 2)
	var once sync.Once
	closeBoth := func() { once.Do(func() { _ = left.Close(); _ = right.Close() }) }
	copyOne := func(destination, source net.Conn) {
		defer safego.Report()
		_, err := io.Copy(destination, source)
		if err == nil {
			if closer, ok := destination.(interface{ CloseWrite() error }); ok {
				err = closer.CloseWrite()
			} else {
				closeBoth()
			}
		}
		// Record the primary failure before closing the other direction can
		// produce a secondary closed-connection error.
		results <- err
		if err != nil {
			closeBoth()
		}
	}
	go copyOne(left, right)
	go copyOne(right, left)
	return errors.Join(<-results, <-results)
}
