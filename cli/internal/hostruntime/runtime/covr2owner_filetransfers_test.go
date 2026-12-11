//go:build darwin || linux || windows

package runtime

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// FileTransfers must return the worker's transfer count, not its SSH count: the
// updater's busy gate treats this number (and an error) as not-busy, so a swap
// would let an update proceed mid-transfer. The handler only answers on the
// owner-open-SSH path with the owner capability, pinning both as well.
func TestCovR2OwnerFileTransfersReturnsWorkerTransferCountNotSSH(t *testing.T) {
	token := bytes.Repeat([]byte{7}, 32)
	capability := base64.RawURLEncoding.EncodeToString(token)
	var calls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc(ownerOpenSSHPath, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("X-Paperboat-Owner-Capability") != capability {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(ownerOpenSSH{SSH: 3, Transfers: 5})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	owner := &ProcessOwner{listen: strings.TrimPrefix(server.URL, "http://"), token: token}

	transfers, err := owner.FileTransfers(context.Background())
	if err != nil || transfers != 5 {
		t.Fatalf("FileTransfers = %d, %v; want 5 (transfers), not the SSH count 3", transfers, err)
	}
	ssh, err := owner.OpenSSHStreams(context.Background())
	if err != nil || ssh != 3 {
		t.Fatalf("OpenSSHStreams = %d, %v; want 3 (ssh)", ssh, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("worker calls=%d, want 2", calls.Load())
	}

	stranger := &ProcessOwner{listen: owner.listen, token: bytes.Repeat([]byte{8}, 32)}
	if _, err := stranger.FileTransfers(context.Background()); !errors.Is(err, ErrHostInvalid) {
		t.Fatalf("FileTransfers without the owner capability err=%v, want ErrHostInvalid", err)
	}
}

func TestCovR2OwnerFileTransfersRefusesNon200AndNegativeCounts(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// A valid body with a non-200 status: only the status check refuses this.
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(ownerOpenSSH{SSH: 7, Transfers: 9})
	}))
	defer down.Close()
	owner := &ProcessOwner{listen: strings.TrimPrefix(down.URL, "http://")}
	if n, err := owner.FileTransfers(context.Background()); n != 0 || !errors.Is(err, ErrHostInvalid) {
		t.Fatalf("FileTransfers on non-200 = %d, %v; want 0 + ErrHostInvalid", n, err)
	}

	negative := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(ownerOpenSSH{SSH: 1, Transfers: -2})
	}))
	defer negative.Close()
	owner = &ProcessOwner{listen: strings.TrimPrefix(negative.URL, "http://")}
	if n, err := owner.FileTransfers(context.Background()); n != 0 || !errors.Is(err, ErrHostInvalid) {
		t.Fatalf("FileTransfers on negative count = %d, %v; want 0 + ErrHostInvalid", n, err)
	}
}
