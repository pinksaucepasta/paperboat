package main

import (
	"bytes"
	"io"

	"github.com/pinksaucepasta/paperboat/cli/internal/paste"
)

var (
	bracketedPasteStart = []byte("\x1b[200~")
	bracketedPasteEnd   = []byte("\x1b[201~")
)

// escapeInput reads ssh-style escapes from typed input: Enter ~ r reconnects, Enter ~ . disconnects, ~~ sends ~.
// The ~ counts only at the start of a line and never inside a bracketed paste; keystrokes queued into one chunk are
// read byte by byte, as OpenSSH does.
type escapeInput struct {
	*paste.Interceptor              // Abort, Discard, Close and Errors pass through
	out                   io.Writer // the interceptor; a recorder in tests
	reconnect, disconnect func()
	lineStart, tilde      bool
	inPaste               bool
	tail                  []byte
}

func newEscapeInput(dest *paste.Interceptor, reconnect, disconnect func()) *escapeInput {
	return &escapeInput{Interceptor: dest, out: dest, reconnect: reconnect, disconnect: disconnect, lineStart: true}
}

func (e *escapeInput) Write(p []byte) (int, error) {
	// Byte by byte, like OpenSSH's process_escapes (clientloop.c): queued keystrokes arrive as one chunk, so Enter ~ .
	// typed quickly must still detach. Inside a bracketed paste (tracked per byte across writes) nothing is an escape.
	out := make([]byte, 0, len(p)+1)
	flush := func() error {
		if len(out) == 0 {
			return nil
		}
		_, err := e.out.Write(out)
		out = out[:0]
		return err
	}
	for _, b := range p {
		e.tail = append(e.tail, b)
		if len(e.tail) > len(bracketedPasteStart) {
			e.tail = e.tail[len(e.tail)-len(bracketedPasteStart):]
		}
		if bytes.HasSuffix(e.tail, bracketedPasteStart) {
			e.inPaste = true
		} else if bytes.HasSuffix(e.tail, bracketedPasteEnd) {
			e.inPaste = false
		}
		if e.tilde {
			e.tilde = false
			switch {
			case b == 'r' && !e.inPaste:
				if err := flush(); err != nil {
					return 0, err
				}
				e.lineStart = true
				e.reconnect()
				continue
			case b == '.' && !e.inPaste:
				if err := flush(); err != nil {
					return 0, err
				}
				e.disconnect()
				return len(p), nil
			case b == '~':
				out = append(out, '~')
				e.lineStart = false
				continue
			default:
				out = append(out, '~')
			}
		} else if e.lineStart && !e.inPaste && b == '~' {
			e.tilde = true
			continue
		}
		out = append(out, b)
		e.lineStart = b == '\r' || b == '\n'
	}
	if err := flush(); err != nil {
		return 0, err
	}
	return len(p), nil
}
