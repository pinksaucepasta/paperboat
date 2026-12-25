//go:build linux

package mobile

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
)

const (
	boundMachine    = `{"id":"mch_1","environment_id":"env_1","alias":"nas","platform":"linux","installation_generation":1,"capabilities":{"file_receive":{"configured":true,"observed":true}}}`
	boundDescriptor = `{"endpoint":"https://mch_1/v1/file-transfers","source_machine_id":"machine_1","destination_machine_id":"mch_1","initiating_user_id":"acct_me","auth":{"method":"bearer","token":"t","expires_at":"2099-01-01T00:00:00Z","access_session_id":"sess_1"},"policy":{"revision":"r1","max_batch_files":10,"automatic_max_batch_bytes":1000000,"max_concurrent_transfers":1,"retention_seconds":3600,"delivery_timeout_seconds":60,"max_pending_spool_bytes":1000000}}`
	boundPrepared   = `{"request":{"request_id":"req_1","status":"not_required"},"file_transfer_mode":"automatic","descriptor":` + boundDescriptor + `}`
)

// override sets a package variable for one test.
func override[T any](t *testing.T, v *T, value T) {
	t.Helper()
	old := *v
	*v = value
	t.Cleanup(func() { *v = old })
}

type silentLease struct{}

func (silentLease) OpenTransferStream(ctx context.Context) (net.Conn, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (silentLease) Close() error { return nil }

// startBoundSend starts a send of one file against a server that answers it up to its stream (the machine, the
// prepare, which never answers when hang is set, and the release). The stream itself never answers, unless the test
// replaces sendBatch. It returns where the send's events arrive.
func startBoundSend(t *testing.T, hang bool) *eventPlatform {
	t.Helper()
	free := make(chan struct{})
	c, ap := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/machines/mch_1":
			fmt.Fprint(w, `{"data":`+boundMachine+`}`)
		case r.URL.Path == "/v1/team-inbox/send-mode":
			fmt.Fprint(w, `{"data":{"own":true}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sends/prepare":
			if hang {
				// The server notices a closed client only after the body is read; unread, the handler would outlive
				// the request and block the test server's Close.
				_, _ = io.Copy(io.Discard, r.Body)
				select {
				case <-r.Context().Done():
				case <-free:
				}
				return
			}
			fmt.Fprint(w, `{"data":`+boundPrepared+`}`)
		default:
			fmt.Fprint(w, `{"data":{}}`)
		}
	})
	t.Cleanup(func() { close(free) }) // runs before the server's Close
	override(t, &prepareSendLease, func(context.Context, *session, resolver.ConnectInfo, string) (tunnel.DirectTransferStreamOpener, error) {
		return silentLease{}, nil
	})
	fd := detachedFD(t, "photo.jpg", "hello")
	transferID(t)(c.SendFiles("mch_1", fmt.Sprintf(`[{"fd":%d,"name":"photo.jpg","size":5}]`, fd)))
	return &ap.eventPlatform
}

// A setup call that never answers ends at sendStep with the step named, not at the HTTP client's 10 s (or the app's
// patience). Without withStepTimeout around PrepareSend the failure arrives only when the client gives up.
func TestSendSetupStepEndsAtItsBound(t *testing.T) {
	override(t, &sendStep, 300*time.Millisecond)
	start := time.Now()
	p := startBoundSend(t, true)
	failed := waitTransfer(t, p, "failed")
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the send failed after %v, want about sendStep", took)
	}
	if msg, _ := failed["message"].(string); !strings.Contains(msg, "Paperboat could not send to nas") {
		t.Fatalf("failed = %v, want the step named", failed)
	}
}

// A send whose stream never carries a byte ends at sendStart with the connect error and Retry, instead of waiting in
// the client's 32-minute recovery. Without the sendStart timer the send stays Waiting and no failed event comes.
func TestSendWithNoBytesEndsAtItsBound(t *testing.T) {
	override(t, &sendStart, 400*time.Millisecond)
	p := startBoundSend(t, false)
	failed := waitTransfer(t, p, "failed")
	if msg, _ := failed["message"].(string); !strings.Contains(msg, "Paperboat could not connect to nas") || !strings.Contains(msg, "tap Retry") {
		t.Fatalf("failed = %v, want the connect error", failed)
	}
}

// Once the first MiB is committed the no-data bound no longer applies: a send still running after sendStart is not
// cut. Without noBytes.Stop in Committed the context is cancelled at sendStart and the send fails.
func TestSendThatCommittedBytesIsNotCutAtTheNoDataBound(t *testing.T) {
	var cut atomic.Bool
	override(t, &sendStart, 300*time.Millisecond)
	override(t, &sendBatch, func(ctx context.Context, native *filetransfer.NativeClient, _, _ string, _ []filetransfer.Source) ([]string, error) {
		native.Committed("ft_1", 1<<20)
		select {
		case <-ctx.Done():
			cut.Store(true)
			return nil, ctx.Err()
		case <-time.After(900 * time.Millisecond):
			return []string{"/home/a/Paperboat Inbox/photo.jpg"}, nil
		}
	})
	p := startBoundSend(t, false)
	done := waitTransfer(t, p, "done")
	if paths := fmt.Sprint(done["paths"]); paths != "[/home/a/Paperboat Inbox/photo.jpg]" {
		t.Fatalf("done = %v", done)
	}
	if cut.Load() {
		t.Fatal("the send was cancelled at the no-data bound after it committed bytes")
	}
}

// Files for many machines: a few sends run at once, the next starts when one ends, and none is refused.
func TestSendsToManyMachinesTakeTurns(t *testing.T) {
	const machines = maxSends + 5
	c, ap := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		id, isMachine := strings.CutPrefix(r.URL.Path, "/v1/machines/")
		switch {
		case r.Method == http.MethodGet && isMachine && !strings.Contains(id, "/"):
			fmt.Fprint(w, `{"data":`+strings.ReplaceAll(boundMachine, "mch_1", id)+`}`)
		case r.URL.Path == "/v1/team-inbox/send-mode":
			fmt.Fprint(w, `{"data":{"own":true}}`)
		case r.URL.Path == "/v1/sends/prepare":
			body, _ := io.ReadAll(r.Body)
			for i := range machines {
				if id := fmt.Sprintf("mch_%d", i+1); strings.Contains(string(body), `"`+id+`"`) {
					fmt.Fprint(w, `{"data":`+strings.ReplaceAll(boundPrepared, "mch_1", id)+`}`)
				}
			}
		default:
			fmt.Fprint(w, `{"data":{}}`)
		}
	})
	override(t, &prepareSendLease, func(context.Context, *session, resolver.ConnectInfo, string) (tunnel.DirectTransferStreamOpener, error) {
		return silentLease{}, nil
	})
	var running atomic.Int32
	var tooMany atomic.Bool
	next := make(chan struct{})
	override(t, &sendBatch, func(ctx context.Context, _ *filetransfer.NativeClient, _, _ string, _ []filetransfer.Source) ([]string, error) {
		if running.Add(1) > maxSends {
			tooMany.Store(true)
		}
		defer running.Add(-1)
		select {
		case <-next:
			return []string{"/x/photo.jpg"}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	for i := range machines {
		transferID(t)(c.SendFiles(fmt.Sprintf("mch_%d", i+1), fmt.Sprintf(`[{"fd":%d,"name":"photo.jpg","size":5}]`, detachedFD(t, "photo.jpg", "hello"))))
	}
	for range machines - maxSends {
		if waiting := waitTransfer(t, &ap.eventPlatform, "waiting"); waiting["message"] != "Waiting for other sends to finish." {
			t.Fatalf("waiting = %v", waiting)
		}
	}
	for range machines {
		next <- struct{}{}
	}
	for range machines {
		waitTransfer(t, &ap.eventPlatform, "done")
	}
	if tooMany.Load() {
		t.Fatalf("more than %d sends ran at once", maxSends)
	}
}
