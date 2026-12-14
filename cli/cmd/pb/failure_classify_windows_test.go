//go:build windows

package main

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"syscall"
	"testing"

	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
)

// GO-6F: a refused dial on Windows is Winsock 10061, an operational failure and a transient one; an errno that is not
// about the connection (10055, no buffer space) is still reported.
func TestARefusedDialOnWindowsIsOperational(t *testing.T) {
	_, dialErr := net.Dial("tcp", "127.0.0.1:1")
	if dialErr == nil {
		t.Skip("something listens on 127.0.0.1:1")
	}
	request := &url.Error{Op: "Post", URL: "http://127.0.0.1:1", Err: dialErr}
	err := &clientapi.CallFailure{Message: "paperboat-server request failed", Err: fmt.Errorf("control request failed: %w", request)}
	if kind := classifyCommandFailure(err).kind; kind != commandOperational {
		t.Fatalf("kind = %v, want commandOperational for %v", kind, err)
	}
	if !retryableInitialConnectFailure(err) {
		t.Fatalf("not retried: %v", err)
	}
	for name, other := range map[string]error{
		"other winsock errno": syscall.Errno(10055),
		"refused and a fault": errors.Join(err, errors.New("bug")),
	} {
		if classifyCommandFailure(other).kind != commandUnexpected {
			t.Fatalf("%s: no longer reported", name)
		}
	}
}
