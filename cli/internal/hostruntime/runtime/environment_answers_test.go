//go:build darwin || linux || windows

package runtime

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
)

// A machine that starts again while Paperboat cannot be reached still delivers the ENV it last got, from sealed files only;
// after a refusal there is nothing left to deliver.
func TestLastAnswerOutlivesARestart(t *testing.T) {
	plane := newLayerControlPlane(t)
	const values = "[VALUE=one] <nil>"
	if got := plane.launched(); got != values {
		t.Fatal(got)
	}
	first := plane.service
	offline := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	})
	restart := func(transport http.RoundTripper) {
		plane.service = newLayerEnvironmentService(first.stateRoot, first.base, transport, first.registration, first.credentials, first.observationCredentials)
	}
	raw, err := os.ReadFile(first.answersFile())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("VALUE")) {
		t.Fatal("a name is on the disk in the clear")
	}
	restart(offline)
	if got := plane.launched(); got != values {
		t.Fatalf("offline after a restart: %s", got)
	}
	if _, err := plane.service.ownerLaunchContext(context.Background(), "personal", "account_1"); err != nil {
		t.Fatalf("pb env offline after a restart: %v", err)
	}
	if _, err := plane.service.ownerLaunchContext(context.Background(), "personal", "account_2"); err == nil {
		t.Fatal("another account was taken for the owner")
	}
	// A busy or broken Paperboat does not answer: the ENV stays, now and after the next restart.
	for _, status := range []int{http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable} {
		busy := roundTripFunc(func(request *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"unavailable"}}`)), Request: request}, nil
		})
		restart(first.transport)
		if got := plane.launched(); got != values {
			t.Fatal(got)
		}
		plane.service.transport = busy
		if got := plane.launched(); got != values {
			t.Fatalf("%d: %s", status, got)
		}
		restart(busy)
		if got := plane.launched(); got != values {
			t.Fatalf("%d after a restart: %s", status, got)
		}
		if _, err := plane.service.ownerLaunchContext(context.Background(), "personal", "account_1"); err != nil {
			t.Fatalf("pb env, %d after a restart: %v", status, err)
		}
	}
	if kept := plane.service.keptLayers(); len(kept) != 1 || len(kept[0].Layers) != 1 {
		t.Fatalf("the layer store is told of %+v", kept)
	}
	restart(first.transport)
	plane.mu.Lock()
	plane.withdrawn = true
	plane.mu.Unlock()
	if got := plane.launched(); got == values {
		t.Fatal("a refused machine got its values")
	}
	restart(offline)
	if got := plane.launched(); got == values {
		t.Fatal("the values from before the refusal came back")
	}
	if err := os.WriteFile(first.answersFile(), bytes.Replace(raw, []byte("account_1"), []byte("account_9"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	restart(offline)
	if got := plane.launched(); got == values {
		t.Fatal("a changed file was believed")
	}
}
