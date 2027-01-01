//go:build linux

package appcore

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
)

// The core alone sends the files and makes the link, so it needs no screen. A link that failed is made again without
// another upload, with new choices; one the server already made is waited for, not made twice.
func TestSendFilesToShareEndsInOneLinkAndRetriesOnlyTheLink(t *testing.T) {
	c, p, m := machineCore(t, func(w http.ResponseWriter, _ *http.Request) {
		inboxList(w, 2, `{"id":"0123456789abcdef","name":"photo (2).jpg","size":5,"received_at":"2026-12-01T10:00:00Z"}`,
			`{"id":"fedcba9876543210","name":"photo.jpg","size":5,"received_at":"2026-12-01T09:00:00Z"}`)
	})
	now := time.Now().UTC().Truncate(time.Second)
	deadline := now.Add(8 * time.Hour)
	lease := api.TunnelLease{ID: "prv_01", AccountID: "acct_me", ActorID: "acct_me",
		OwnerMachineID: "mch_1", OwnerSessionID: "console_01", OwnerSessionKind: "foreground", Target: api.TunnelTarget{Scheme: "file", Address: "0123456789abcdef"},
		AccessMode: "public", Endpoint: "https://quiet-river-7.tunnel.example.test", EndpointState: "ready", LeaseDeadline: now.Add(time.Hour), UserDeadline: &deadline,
		State: "ready", CreatedAt: now, LastRenewedAt: now, Generation: 1, ETag: `"ptv1:tunnel:cHJ2XzAx:1"`}
	var shares, uploads, waits atomic.Int32
	var asked atomic.Value
	m.server.Store(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/machines/mch_1":
			fmt.Fprint(w, `{"data":`+boundMachine+`}`)
		case "/v1/client-configuration":
			fmt.Fprint(w, `{"data":{"version":"1","machines_url":"https://console.example.test/machines","shared_file_max_bytes":2097152}}`)
		case "/v1/team-inbox/send-mode":
			fmt.Fprint(w, `{"data":{"own":true}}`)
		case "/v1/sends/prepare":
			fmt.Fprint(w, `{"data":`+boundPrepared+`}`)
		case "/v1/machines/mch_1/inbox/share":
			body, _ := io.ReadAll(r.Body)
			asked.Store(string(body))
			if shares.Add(1) == 1 {
				refuse(w, http.StatusConflict, "machine_offline")
				return
			}
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, `{"data":{"schema":"paperboat.tunnel/v1","kind":"operation","id":"op_01","resource_kind":"tunnel","resource_id":"prv_01","phase":"connecting","state":"running","progress":1,"retrying":false,"correlation_id":"correlation_01","created_at":"2026-08-30T12:00:00Z","updated_at":"2026-08-30T12:00:00Z"}}`)
		case "/v1/tunnels/prv_01":
			if waits.Add(1) == 1 {
				refuse(w, http.StatusBadRequest, "invalid_request")
				return
			}
			data, _ := json.Marshal(lease)
			w.Header().Set("ETag", lease.ETag)
			fmt.Fprint(w, `{"data":`+string(data)+`}`)
		default:
			fmt.Fprint(w, `{"data":{}}`)
		}
	}))
	override(t, &prepareSendLease, func(context.Context, *session, resolver.ConnectInfo, string) (tunnel.DirectTransferStreamOpener, error) {
		return silentLease{}, nil
	})
	override(t, &sendBatch, func(context.Context, *filetransfer.NativeClient, string, string, []filetransfer.Source) ([]string, error) {
		uploads.Add(1)
		return []string{"/home/a/Paperboat Inbox/photo (2).jpg"}, nil
	})
	id := transferID(t)(c.SendFilesToShare("mch_1", fmt.Sprintf(`[{"fd":%d,"name":"photo.jpg","size":5}]`, detachedFD(t, "photo.jpg", "hello")), "private", "ana@example.test, *@company.test", 24))
	marker := filepath.Join(c.unfinishedDir(), id)

	failed := waitTransfer(t, &p.eventPlatform, "failed")
	if text, _ := failed["message"].(string); !strings.HasPrefix(text, "The files arrived, but there is no link yet. ") || failed["share"] != true || failed["linkMade"] != nil {
		t.Fatalf("a refused link = %v", failed)
	}
	if body := asked.Load().(string); !strings.Contains(body, `"0123456789abcdef"`) || strings.Contains(body, "fedcba9876543210") || !strings.Contains(body, `"private"`) || !strings.Contains(body, `"allowed_emails":["ana@example.test","*@company.test"]`) {
		t.Fatalf("the link was asked for %s, want the file under the name the machine gave it", body)
	}
	idle(t, c, id)
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("a share that waits for Retry left nothing for a killed app: %v", err)
	}
	// An app whose screen was closed hears of it again.
	if out := call(t, c, "core.state", `{"start":true}`); out["notice"] != nil {
		t.Fatalf("notice = %v while the share is still here", out["notice"])
	}
	if again := waitTransfer(t, &p.eventPlatform, "failed"); again["message"] != failed["message"] {
		t.Fatalf("told again = %v", again)
	}

	call(t, c, "files.retry", `{"transferId":"`+id+`","accessMode":"public","lifetimeHours":8}`)
	if made := waitTransfer(t, &p.eventPlatform, "failed"); made["linkMade"] != true || !strings.Contains(asked.Load().(string), `"public"`) || strings.Contains(asked.Load().(string), "allowed_emails") {
		t.Fatalf("a made link that is not ready = %v, asked %s", made, asked.Load())
	}
	idle(t, c, id)
	call(t, c, "files.retry", `{"transferId":"`+id+`","accessMode":"private","lifetimeHours":1}`)
	done := waitTransfer(t, &p.eventPlatform, "done")
	link, _ := done["link"].(map[string]any)
	if link["url"] != lease.Endpoint || link["id"] != "prv_01" || link["access"] != "anyone" || link["expiresAt"] != deadline.Format(time.RFC3339) {
		t.Fatalf("done = %v", done)
	}
	if uploads.Load() != 1 || shares.Load() != 2 {
		t.Fatalf("%d uploads and %d links asked for, want 1 and 2", uploads.Load(), shares.Load())
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("a finished share still counts as unfinished: %v", err)
	}
	fd := detachedFD(t, "a.txt", "a")
	if _, err := c.SendFilesToShare("mch_1", fmt.Sprintf(`[{"fd":%d,"name":"a.txt","size":1}]`, fd), "private", "ana@example.test bob", 8); err == nil || !strings.Contains(err.Error(), "bob isn't an email") {
		t.Errorf("a list with bob = %v", err)
	}
	for _, bad := range []string{"everyone", ""} {
		fd := detachedFD(t, "a.txt", "a")
		if _, err := c.SendFilesToShare("mch_1", fmt.Sprintf(`[{"fd":%d,"name":"a.txt","size":1}]`, fd), bad, "", 8); err == nil || fdOpen(fd) {
			t.Errorf("a share for %q was taken (%v) or its file kept open", bad, err)
		}
	}
}

// What a killed app was sending is said once, at the next start with a screen.
func TestASendThatAKilledAppLeftIsSaidOnceAtTheNextStart(t *testing.T) {
	c, _ := apiCore(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"data":{}}`) })
	c.markUnfinished(&transfer{id: "x_1", name: "holiday", share: &sharing{}})
	c.markUnfinished(&transfer{id: "x_2", name: "a.txt"})
	c.markUnfinished(&transfer{id: "x_3", name: "a.txt"})
	if out := call(t, c, "core.state", `{}`); out["notice"] != nil {
		t.Fatalf("notice = %v without a screen", out["notice"])
	}
	const want = "Sharing holiday and Sending a.txt did not finish because Paperboat was stopped. Choose the files again."
	if out := call(t, c, "core.state", `{"start":true}`); out["notice"] != want {
		t.Fatalf("notice = %v, want %q", out["notice"], want)
	}
	if out := call(t, c, "core.state", `{"start":true}`); out["notice"] != nil {
		t.Fatalf("said again: %v", out["notice"])
	}
}

// What is too much for one link is refused before any of it is sent, and its files are closed.
func TestSendFilesToShareRefusesTooMuchBeforeSending(t *testing.T) {
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/client-configuration" {
			t.Errorf("asked for %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"data":{"version":"1","machines_url":"https://console.example.test/machines","shared_file_max_bytes":2097152}}`)
	})
	fd := detachedFD(t, "a.txt", "hello")
	_, err := c.SendFilesToShare("mch_1", fmt.Sprintf(`[{"fd":%d,"name":"a.txt","size":-1},{"name":"photos","folder":[{"path":"b","uri":""},{"path":"b/c.jpg","uri":"content://c","size":2097148}]}]`, fd), "private", "", 24)
	if err == nil || !strings.Contains(err.Error(), "file_too_large") || !strings.Contains(err.Error(), "Up to 2 MB can be shared as one link.") {
		t.Fatalf("too large = %v", err)
	}
	c.mu.Lock()
	kept := len(c.transfers)
	c.mu.Unlock()
	if fdOpen(fd) || kept != 0 {
		t.Fatalf("the refused send kept %d transfers or its file open", kept)
	}
}

func TestShareRulesAreTheWorkspacesAndClosedWhenUnknown(t *testing.T) {
	var down atomic.Bool
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case down.Load():
			refuse(w, http.StatusBadRequest, "invalid_request")
		case r.URL.Path == "/v1/workspaces":
			_, _ = io.WriteString(w, `{"data":{"items":[{"id":"personal","name":"Personal","kind":"personal","role":"owner","default_access":{"tunnels":"public"}}]}}`)
		case r.URL.Path == "/v1/billing/workspaces/personal":
			_, _ = io.WriteString(w, `{"data":{"browser_sign_in_required":true}}`)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	if out := call(t, c, "files.shareRules", `{}`); out["defaultAccess"] != "public" || out["signInRequired"] != true {
		t.Fatalf("files.shareRules = %v", out)
	}
	down.Store(true)
	if out := call(t, c, "files.shareRules", `{}`); out["defaultAccess"] != "private" || out["signInRequired"] != false {
		t.Fatalf("files.shareRules without an answer = %v", out)
	}
}
