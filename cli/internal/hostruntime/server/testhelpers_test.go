package server

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/nativeproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

// tellsWhatTheSessionShows: a terminal stream says who is attached, the title, the folder and the program between its
// output whenever one of them changed, so tests of anything else read past it.
func tellsWhatTheSessionShows(frame []byte) bool {
	return bytes.Contains(frame, []byte(`"event":"participants"`))
}

// testReadFrame reads the next structured frame that is not that event.
func testReadFrame(r io.Reader) (protocol.Frame, error) {
	for {
		frame, err := protocol.ReadFrame(r)
		if err != nil || !tellsWhatTheSessionShows(frame.Payload) {
			return frame, err
		}
	}
}

// testReadBinaryFrame is a test-only copy of the deleted
// protocol.ReadBinaryFrame: server tests read the binary frames the live
// server writes.
func testReadBinaryFrame(r io.Reader) (protocol.BinaryFrame, error) {
	const binaryHeaderLen = 9
	var prefix [4]byte
	if _, err := io.ReadFull(r, prefix[:]); err != nil {
		return protocol.BinaryFrame{}, err
	}
	n := binary.BigEndian.Uint32(prefix[:])
	if n < binaryHeaderLen {
		return protocol.BinaryFrame{}, &protocol.Error{Code: protocol.InvalidFrame, Cause: errors.New("binary header is truncated")}
	}
	if n > protocol.MaxBinaryFrame {
		return protocol.BinaryFrame{}, &protocol.Error{Code: protocol.Oversized}
	}
	var header [binaryHeaderLen]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return protocol.BinaryFrame{}, &protocol.Error{Code: protocol.InvalidFrame, Cause: err}
	}
	if header[0] == '{' {
		event := make([]byte, int(n)-binaryHeaderLen)
		if _, err := io.ReadFull(r, event); err != nil {
			return protocol.BinaryFrame{}, &protocol.Error{Code: protocol.InvalidFrame, Cause: err}
		}
		if tellsWhatTheSessionShows(event) {
			return testReadBinaryFrame(r)
		}
	}
	if header[0] != protocol.Stdout && header[0] != protocol.Stderr && header[0] != protocol.TerminalInput {
		return protocol.BinaryFrame{}, &protocol.Error{Code: protocol.UnsupportedChannel}
	}
	f := protocol.BinaryFrame{Channel: header[0], StartSequence: binary.BigEndian.Uint64(header[1:])}
	f.Data = make([]byte, int(n)-binaryHeaderLen)
	if _, err := io.ReadFull(r, f.Data); err != nil {
		return protocol.BinaryFrame{}, &protocol.Error{Code: protocol.InvalidFrame, Cause: err}
	}
	if _, err := f.EndSequence(); err != nil {
		return protocol.BinaryFrame{}, err
	}
	return f, nil
}

// testWritePreface is a test-only copy of the deleted
// nativeproto.WritePreface: server tests act as the native client.
func testWritePreface(w io.Writer, p nativeproto.Preface) error {
	var zeroID [nativeproto.ConnectionIDSize]byte
	validLengths := (p.Role == nativeproto.RoleControl || p.Role == nativeproto.RoleUnified) && len(p.Binding) == 0 ||
		(p.Role == nativeproto.RoleInput || p.Role == nativeproto.RoleOutput) && len(p.Binding) == nativeproto.BindingSize && len(p.Token) == 0
	if p.ConnectionID == zeroID || len(p.Token) > nativeproto.MaxTokenSize || !validLengths {
		return nativeproto.ErrPreface
	}
	buffer := make([]byte, 26+len(p.Binding)+len(p.Token))
	copy(buffer[:4], nativeproto.Magic[:])
	buffer[4], buffer[5] = nativeproto.Version, p.Role
	copy(buffer[6:22], p.ConnectionID[:])
	binary.BigEndian.PutUint16(buffer[22:24], uint16(len(p.Binding)))
	binary.BigEndian.PutUint16(buffer[24:26], uint16(len(p.Token)))
	copy(buffer[26:], p.Binding)
	copy(buffer[26+len(p.Binding):], p.Token)
	for len(buffer) != 0 {
		n, err := w.Write(buffer)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		buffer = buffer[n:]
	}
	return nil
}

// newTestNativeDispatchClient is a test-only copy of the deleted
// NewNativeDispatchClient (including its validation, which tests assert on
// the error path): server tests are in this package, so they can build the
// client the production code no longer constructs.
func newTestNativeDispatchClient(config NativeDispatchClientConfig) (*NativeDispatchClient, error) {
	host, _, err := net.SplitHostPort(config.Address)
	ip := net.ParseIP(host)
	if err != nil || ip == nil || !ip.IsLoopback() || len(config.Token) < 32 || len(config.Token) > 128 || config.DialTimeout <= 0 || config.DialTimeout > 30*time.Second {
		return nil, ErrStreamAuthorization
	}
	return &NativeDispatchClient{config: config}, nil
}
