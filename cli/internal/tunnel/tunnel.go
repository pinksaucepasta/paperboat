// Package tunnel attaches to an enrolled machine's terminal through its authorized
// native peer stream. Tunnel and Conn expose the same contract to the CLI and tests.
package tunnel

import (
	"context"
	"io"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
)

var ErrInputEOFUnsupported = native.ErrInputEOFUnsupported

// Conn is an attached remote terminal: a bidirectional byte stream plus the
// out-of-band controls a PTY needs.
type Conn interface {
	io.ReadWriteCloser
	// Resize propagates a local terminal resize to the remote PTY.
	Resize(rows, cols uint16) error
	// Wait blocks until the remote session ends and returns its exit code.
	Wait() (exitCode int, err error)
}

// TerminalRuntimeVersion returns the exact remote pb runtime reported over
// the active terminal transport. It is empty for normal sessions and for
// transports that could not provide optional debug metadata.
func TerminalRuntimeVersion(conn Conn) string {
	if versioned, ok := conn.(interface{ TerminalRuntimeVersion() string }); ok {
		return versioned.TerminalRuntimeVersion()
	}
	return ""
}

type InputHalfCloser interface {
	CloseWrite() error
}

type TerminalCompressionTelemetry struct {
	RawFrames, ZstdFrames       uint64
	DecodedBytes, EncodedBytes  uint64
	DecodeNanos, DecodeFailures uint64
}

type terminalCompressionReporter interface {
	TerminalCompressionTelemetry() TerminalCompressionTelemetry
}

func readBufferedChunksWithWait(p []byte, pending *[]byte, out <-chan []byte, wait time.Duration) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n := 0
	if len(*pending) > 0 {
		copied := copy(p, *pending)
		n += copied
		*pending = (*pending)[copied:]
		if n == len(p) {
			return n, nil
		}
	}
	if n == 0 {
		b, ok := <-out
		if !ok {
			return 0, io.EOF
		}
		copied := copy(p, b)
		n += copied
		if copied < len(b) {
			*pending = append(*pending, b[copied:]...)
			return n, nil
		}
	}
	var timer *time.Timer
	var timerC <-chan time.Time
	if wait > 0 {
		timer = time.NewTimer(wait)
		timerC = timer.C
		defer timer.Stop()
	}
	for n < len(p) {
		select {
		case b, ok := <-out:
			if !ok {
				return n, nil
			}
			copied := copy(p[n:], b)
			n += copied
			if copied < len(b) {
				*pending = append(*pending, b[copied:]...)
				return n, nil
			}
		case <-timerC:
			return n, nil
		default:
			if wait <= 0 {
				return n, nil
			}
			select {
			case b, ok := <-out:
				if !ok {
					return n, nil
				}
				copied := copy(p[n:], b)
				n += copied
				if copied < len(b) {
					*pending = append(*pending, b[copied:]...)
					return n, nil
				}
			case <-timerC:
				return n, nil
			}
		}
	}
	return n, nil
}

// Tunnel dials an enrolled machine and attaches its terminal.
type Tunnel interface {
	Dial(ctx context.Context, info resolver.ConnectInfo) (Conn, error)
}
