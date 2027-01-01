//go:build darwin || linux

package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/operation"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
)

func browserTransferFixture(t *testing.T) (*Dispatcher, Authorization) {
	t.Helper()
	d, root := execDispatcher(t)
	durable, err := store.Open(context.Background(), store.Config{Root: filepath.Join(root, "state")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = durable.Close() })
	service, err := filetransfer.New(filetransfer.Config{Root: filepath.Join(root, "transfers"), PublishRoot: func() (string, error) { return filepath.Join(root, "inbox"), nil }, LocalMachineID: "machine_browser", Store: durable})
	if err != nil {
		t.Fatal(err)
	}
	d.config.FileTransfers = service
	created, err := d.config.Sessions.Create(context.Background(), session.CreateRequest{ID: "ses_browser_upload", Name: "upload", Command: pty.Command{Path: "/bin/sh", Args: []string{"-c", "cat"}, CWD: root, Dimensions: pty.Dimensions{Columns: 80, Rows: 24}}})
	if err != nil {
		t.Fatal(err)
	}
	a := Authorization{BrowserTerminal: true, AccountID: "owner", UserID: "owner", MachineID: "machine_browser", SessionID: created.ID, TerminalGeneration: created.Generation, TerminalRole: TerminalRoleOwner, ClientID: "browser_attachment", BrowserAttachmentID: "browser_attachment", ExpiresAt: time.Now().Add(time.Minute)}
	_, err = d.config.Sessions.AttachParticipantAtGeneration(created.ID, session.Participant{AttachmentID: a.BrowserAttachmentID, AccountID: a.AccountID, ClientID: a.ClientID, Role: "owner", Browser: true, ConnectedAt: time.Now()}, 0, created.Generation)
	if err != nil {
		t.Fatal(err)
	}
	return d, a
}
func browserTransferCall(t *testing.T, d *Dispatcher, a Authorization, v any) operation.Outcome {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var decoded browserFileTransferRequest
	if err := decodeStrict(data, &decoded); err != nil {
		t.Fatalf("request decoding: %v", err)
	}
	return d.Handle(context.Background(), a, "file-transfer.v1", data)
}
func browserTransferHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func browserTransferCreate(t *testing.T, d *Dispatcher, a Authorization, batch string, data []byte) store.FileTransfer {
	t.Helper()
	out := browserTransferCall(t, d, a, map[string]any{"action": "create", "batch_id": batch, "files": []filetransfer.File{{Basename: "a file ' literal.bin", Size: int64(len(data)), SHA256: browserTransferHash(data)}}})
	if out.ErrorCode != "" {
		t.Fatalf("create %s", out.ErrorCode)
	}
	var result struct {
		Transfers []store.FileTransfer `json:"transfers"`
	}
	if err := json.Unmarshal(out.Result, &result); err != nil || len(result.Transfers) != 1 {
		t.Fatalf("create result err=%v", err)
	}
	return result.Transfers[0]
}

// browserTransferStream sends data from offset as a browser does (the request, then the stream's input frames) and
// returns the code that refused or ended it. Data that does not reach the file's end is cut off once it was written.
func browserTransferStream(t *testing.T, d *Dispatcher, a Authorization, id string, offset int64, data []byte) string {
	t.Helper()
	upload, code := browserTransferOpen(t, d, a, id, offset)
	if code != "" {
		return code
	}
	defer upload.Close()
	if err := upload.receive(offset, data); err != nil {
		t.Fatal(err)
	}
	for {
		event := browserTransferEvent(t, upload)
		if event.Event == eventUploadEnd {
			return event.Error
		}
		if event.Written == offset+int64(len(data)) && event.Written < upload.size {
			return ""
		}
	}
}

func browserTransferOpen(t *testing.T, d *Dispatcher, a Authorization, id string, offset int64) (*browserUpload, string) {
	t.Helper()
	request := map[string]any{"action": "stream", "transfer_id": id, "offset": offset}
	out := browserTransferCall(t, d, a, request)
	if out.ErrorCode != "" {
		return nil, out.ErrorCode
	}
	payload, _ := json.Marshal(request)
	stream, opened, err := d.OpenStream(t.Context(), a, "file-transfer.v1", payload, out, false)
	if err != nil || !opened {
		t.Fatalf("stream opened %t: %v", opened, err)
	}
	return stream.(*browserUpload), ""
}

func browserTransferEvent(t *testing.T, upload *browserUpload) browserUploadEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, err := upload.Next(ctx)
	var payload json.RawMessage
	var progress *StreamEvent
	var end *StreamEnd
	switch {
	case errors.As(err, &progress):
		payload = progress.Payload
	case errors.As(err, &end):
		payload = end.Payload
	default:
		t.Fatalf("no event: %v", err)
	}
	var event browserUploadEvent
	if err := json.Unmarshal(payload, &event); err != nil {
		t.Fatal(err)
	}
	return event
}

func TestBrowserFileTransferResumesAndPublishesVerifiedBatch(t *testing.T) {
	d, a := browserTransferFixture(t)
	data := []byte("browser encrypted file content")
	original := browserTransferCreate(t, d, a, "browser_batch_1", data)
	if code := browserTransferStream(t, d, a, original.ID, 0, data[:7]); code != "" {
		t.Fatal(code)
	}
	if out := browserTransferCall(t, d, a, map[string]any{"action": "complete", "transfer_id": original.ID}); out.ErrorCode != "invalid_size" {
		t.Fatalf("partial complete %s", out.ErrorCode)
	}
	// A replacement ticket/attachment preserves source ownership, without persisting a browser key.
	fresh := a
	fresh.ClientID = "fresh_attachment"
	fresh.BrowserAttachmentID = fresh.ClientID
	fresh.Sender = inbox.Sender{Name: "Ana"}
	_, err := d.config.Sessions.AttachParticipantAtGeneration(a.SessionID, session.Participant{AttachmentID: fresh.ClientID, AccountID: a.AccountID, ClientID: fresh.ClientID, Role: "owner", Browser: true, ConnectedAt: time.Now()}, 0, a.TerminalGeneration)
	if err != nil {
		t.Fatal(err)
	}
	resumed := browserTransferCreate(t, d, fresh, "browser_batch_1", data)
	if resumed.ID != original.ID || resumed.CommittedOffset != 7 {
		t.Fatalf("resume changed id or offset %#v", resumed)
	}
	if code := browserTransferStream(t, d, fresh, original.ID, 7, data[7:]); code != "" {
		t.Fatal(code)
	}
	out := browserTransferCall(t, d, fresh, map[string]any{"action": "complete", "transfer_id": original.ID})
	if out.ErrorCode != "" {
		t.Fatal(out.ErrorCode)
	}
	var completed struct {
		Transfer store.FileTransfer `json:"transfer"`
	}
	if err := json.Unmarshal(out.Result, &completed); err != nil {
		t.Fatal(err)
	}
	if completed.Transfer.State != "published" || !filepath.IsAbs(completed.Transfer.ReceiptPath) {
		t.Fatalf("completion %#v", completed.Transfer)
	}
	content, err := os.ReadFile(completed.Transfer.ReceiptPath)
	if err != nil || !bytes.Equal(content, data) {
		t.Fatalf("published integrity err=%v", err)
	}
	if got := sentBy(t, completed.Transfer.ReceiptPath); got != "Ana" {
		t.Fatalf("the file is from %q", got)
	}
	out = browserTransferCall(t, d, fresh, map[string]any{"action": "get", "transfer_id": original.ID})
	if out.ErrorCode != "" {
		t.Fatal(out.ErrorCode)
	}
	var inspected struct {
		Transfer store.FileTransfer `json:"transfer"`
	}
	_ = json.Unmarshal(out.Result, &inspected)
	if inspected.Transfer.ReceiptPath != completed.Transfer.ReceiptPath {
		t.Fatal("get did not return actual published path")
	}
}

func TestBrowserFileTransferRejectsAuthorityAndMalformedStreams(t *testing.T) {
	d, a := browserTransferFixture(t)
	data := []byte("verified")
	transfer := browserTransferCreate(t, d, a, "browser_batch_security", data)
	for _, name := range []string{"viewer", "interactive", "native", "account", "machine", "session", "generation", "revoked", "attachment"} {
		t.Run(name, func(t *testing.T) {
			bad := a
			switch name {
			case "viewer":
				bad.TerminalRole = TerminalRoleViewer
			case "interactive":
				bad.TerminalRole = TerminalRoleInteractive
			case "native":
				bad.BrowserTerminal = false
			case "account":
				bad.AccountID = "other"
				bad.UserID = "other"
			case "machine":
				bad.MachineID = "other"
			case "session":
				bad.SessionID = "other"
			case "generation":
				bad.TerminalGeneration++
			case "revoked":
				bad.Revoked = &atomic.Bool{}
				bad.Revoked.Store(true)
			case "attachment":
				bad.BrowserAttachmentID = "other"
				bad.ClientID = "other"
			}
			out := browserTransferCall(t, d, bad, map[string]any{"action": "get", "transfer_id": transfer.ID})
			if out.ErrorCode == "" {
				t.Fatal("unauthorized transfer access")
			}
		})
	}
	for _, offset := range []int64{-1, 3, int64(len(data)), 1 << 40} {
		if code := browserTransferStream(t, d, a, transfer.ID, offset, data); code != "offset_conflict" {
			t.Fatalf("stream from %d: %q", offset, code)
		}
	}
	if out := browserTransferCall(t, d, a, map[string]any{"action": "get", "transfer_id": transfer.ID, "offset": 0}); out.ErrorCode != "invalid_request" {
		t.Fatal("unused field accepted")
	}
	changed := browserTransferCall(t, d, a, map[string]any{"action": "create", "batch_id": "browser_batch_security", "files": []filetransfer.File{{Basename: "changed.bin", Size: int64(len(data)), SHA256: browserTransferHash(data)}}})
	if changed.ErrorCode != "operation_conflict" {
		t.Fatal("changed resume accepted")
	}
	out := browserTransferCall(t, d, a, map[string]any{"action": "cancel", "transfer_id": transfer.ID})
	if out.ErrorCode != "" {
		t.Fatal(out.ErrorCode)
	}
	if code := browserTransferStream(t, d, a, transfer.ID, 0, data); code != "canceled" {
		t.Fatalf("canceled write %s", code)
	}
}

func TestBrowserFileTransferClosedRevocationCancelsBeforeWrite(t *testing.T) {
	d, a := browserTransferFixture(t)
	signal := make(chan struct{})
	close(signal)
	a.RevokedSignal = signal
	out := browserTransferCall(t, d, a, map[string]any{"action": "policy"})
	if out.ErrorCode != "operation_canceled" {
		t.Fatalf("closed revocation accepted: %s", out.ErrorCode)
	}
}

func TestBrowserFileTransferWholeFileIntegrityAndConcurrentResume(t *testing.T) {
	d, a := browserTransferFixture(t)
	data := []byte("verified")
	original := browserTransferCreate(t, d, a, "browser_batch_concurrent", data)
	done := make(chan store.FileTransfer, 2)
	for range 2 {
		go func() {
			out := browserTransferCall(t, d, a, map[string]any{"action": "create", "batch_id": "browser_batch_concurrent", "files": []filetransfer.File{{Basename: original.Basename, Size: original.Size, SHA256: original.SHA256}}})
			var resumed struct {
				Transfers []store.FileTransfer `json:"transfers"`
			}
			if out.ErrorCode != "" || json.Unmarshal(out.Result, &resumed) != nil || len(resumed.Transfers) != 1 {
				done <- store.FileTransfer{}
				return
			}
			done <- resumed.Transfers[0]
		}()
	}
	for range 2 {
		if resumed := <-done; resumed.ID != original.ID {
			t.Fatal("concurrent resume duplicated or changed transfer")
		}
	}
	tampered := []byte("tampered")
	if code := browserTransferStream(t, d, a, original.ID, 0, tampered); code != "" {
		t.Fatal(code)
	}
	if out := browserTransferCall(t, d, a, map[string]any{"action": "complete", "transfer_id": original.ID}); out.ErrorCode != "digest_mismatch" {
		t.Fatalf("whole digest %s", out.ErrorCode)
	}
	if _, err := d.config.FileTransfers.ExistingPublishedPath(context.Background(), original.ID); err == nil {
		t.Fatal("tampered content published")
	}
}

func TestBrowserFileTransferBatchResumeAndAtomicPublication(t *testing.T) {
	d, a := browserTransferFixture(t)
	data := [][]byte{[]byte("first file"), []byte("second file")}
	files := []filetransfer.File{{Basename: "first.txt", Size: int64(len(data[0])), SHA256: browserTransferHash(data[0])}, {Basename: "second.txt", Size: int64(len(data[1])), SHA256: browserTransferHash(data[1])}}
	create := func() []store.FileTransfer {
		t.Helper()
		out := browserTransferCall(t, d, a, map[string]any{"action": "create", "batch_id": "browser_multifile_batch", "files": files})
		if out.ErrorCode != "" {
			t.Fatal(out.ErrorCode)
		}
		var result struct {
			Transfers []store.FileTransfer `json:"transfers"`
		}
		if err := json.Unmarshal(out.Result, &result); err != nil || len(result.Transfers) != 2 {
			t.Fatalf("batch result err=%v", err)
		}
		return result.Transfers
	}
	original := create()
	if code := browserTransferStream(t, d, a, original[0].ID, 0, data[0]); code != "" {
		t.Fatal(code)
	}
	if out := browserTransferCall(t, d, a, map[string]any{"action": "complete", "transfer_id": original[0].ID}); out.ErrorCode != "invalid_size" {
		t.Fatalf("partial batch %s", out.ErrorCode)
	}
	for _, transfer := range original {
		if _, err := d.config.FileTransfers.ExistingPublishedPath(context.Background(), transfer.ID); err == nil {
			t.Fatal("partial batch published")
		}
	}
	resumed := create()
	for i := range original {
		if resumed[i].ID != original[i].ID || resumed[i].Basename != files[i].Basename {
			t.Fatal("batch resume order or identity changed")
		}
	}
	if code := browserTransferStream(t, d, a, original[1].ID, 0, data[1]); code != "" {
		t.Fatal(code)
	}
	for _, transfer := range original {
		if out := browserTransferCall(t, d, a, map[string]any{"action": "complete", "transfer_id": transfer.ID}); out.ErrorCode != "" {
			t.Fatal(out.ErrorCode)
		}
	}
	for i, transfer := range original {
		path, err := d.config.FileTransfers.ExistingPublishedPath(context.Background(), transfer.ID)
		if err != nil {
			t.Fatal(err)
		}
		content, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(content, data[i]) {
			t.Fatalf("batch publication integrity err=%v", err)
		}
	}
}

func TestAdmittedBrowserTransferOutlivesCredentialAndRejectsRevocation(t *testing.T) {
	d, a := browserTransferFixture(t)
	a.ExpiresAt = time.Now().Add(20 * time.Millisecond)
	a.Revoked = &atomic.Bool{}
	transfer := browserTransferCreate(t, d, a, "browser_lifetime_batch", []byte("verified"))
	time.Sleep(time.Until(a.ExpiresAt) + 20*time.Millisecond)
	out := browserTransferCall(t, d, a, map[string]any{"action": "get", "transfer_id": transfer.ID})
	if out.ErrorCode != "" {
		t.Fatalf("admitted transfer expired: %s", out.ErrorCode)
	}
	a.Revoked.Store(true)
	out = browserTransferCall(t, d, a, map[string]any{"action": "get", "transfer_id": transfer.ID})
	if out.ErrorCode == "" {
		t.Fatal("revoked transfer remained accessible")
	}
}

// A browser upload for an app is held in the spool for that app, not published to the Inbox: it completes as
// pending, only that app's own session lists it, and the browser resumes only the app it named.
func TestBrowserFileTransferHoldsUploadForAnApp(t *testing.T) {
	d, a := browserTransferFixture(t)
	data := []byte("for the phone")
	files := []filetransfer.File{{Basename: "photo.jpg", Size: int64(len(data)), SHA256: browserTransferHash(data)}}
	create := func(app string) operation.Outcome {
		return browserTransferCall(t, d, a, map[string]any{"action": "create", "batch_id": "browser_app_batch", "app_id": app, "files": files})
	}
	if out := create("app/../etc"); out.ErrorCode != "invalid_request" {
		t.Fatalf("an app id with a path was accepted: %q", out.ErrorCode)
	}
	for _, own := range []string{a.MachineID, browserTransferSource(a)} {
		if out := create(own); out.ErrorCode != "invalid_request" {
			t.Fatalf("app id %q (this machine or this browser) was accepted: %q", own, out.ErrorCode)
		}
	}
	out := create("app_phone")
	if out.ErrorCode != "" {
		t.Fatal(out.ErrorCode)
	}
	var created struct {
		Transfers []store.FileTransfer `json:"transfers"`
	}
	if err := json.Unmarshal(out.Result, &created); err != nil || len(created.Transfers) != 1 {
		t.Fatalf("create result %v", err)
	}
	id := created.Transfers[0].ID
	if out := create("app_other"); out.ErrorCode != "not_found_or_forbidden" {
		t.Fatalf("resumed another app's batch: %q", out.ErrorCode)
	}
	if code := browserTransferStream(t, d, a, id, 0, data); code != "" {
		t.Fatal(code)
	}
	out = browserTransferCall(t, d, a, map[string]any{"action": "complete", "transfer_id": id})
	if out.ErrorCode != "" {
		t.Fatal(out.ErrorCode)
	}
	var done struct {
		Transfer store.FileTransfer `json:"transfer"`
	}
	if err := json.Unmarshal(out.Result, &done); err != nil || done.Transfer.State != "pending" || done.Transfer.ReceiptPath != "" {
		t.Fatalf("completion %#v %v", done.Transfer, err)
	}
	service := d.config.FileTransfers
	for _, other := range []struct{ client, session string }{{"app_other", a.SessionID}, {"app_phone", "another_session"}} {
		if held, err := service.Pending(context.Background(), other.client, other.session, 10); err != nil || len(held) != 0 {
			t.Fatalf("%v saw the held file: %v %v", other, held, err)
		}
	}
	if held, err := service.Pending(context.Background(), "app_phone", a.SessionID, 10); err != nil || len(held) != 1 || held[0].ID != id {
		t.Fatalf("the app's own session does not list its file: %v %v", held, err)
	}
}

// A batch belongs to the path it was created for: an Inbox batch is not resumed as an app's, nor an app's as the Inbox's.
func TestBrowserFileTransferBatchKeepsItsPath(t *testing.T) {
	d, a := browserTransferFixture(t)
	data := []byte("one file")
	files := []filetransfer.File{{Basename: "one.txt", Size: int64(len(data)), SHA256: browserTransferHash(data)}}
	create := func(batch, app string) string {
		payload := map[string]any{"action": "create", "batch_id": batch, "files": files}
		if app != "" {
			payload["app_id"] = app
		}
		return browserTransferCall(t, d, a, payload).ErrorCode
	}
	if code := create("browser_inbox_path", ""); code != "" {
		t.Fatal(code)
	}
	if code := create("browser_inbox_path", "app_phone"); code != "not_found_or_forbidden" {
		t.Fatalf("an Inbox batch resumed as an app's: %q", code)
	}
	if code := create("browser_app_path", "app_phone"); code != "" {
		t.Fatal(code)
	}
	if code := create("browser_app_path", ""); code != "not_found_or_forbidden" {
		t.Fatalf("an app's batch resumed as the Inbox's: %q", code)
	}
}

// The browser holds itself to the window and sends in order; bytes that break either end the connection, and an upload whose
// browser goes quiet, is canceled or loses its access ends with what arrived kept, so it never holds a transfer slot.
func TestBrowserUploadStreamIsBoundedAndEnds(t *testing.T) {
	idle, check := browserUploadIdle, browserUploadCheck
	t.Cleanup(func() { browserUploadIdle, browserUploadCheck = idle, check })
	d, a := browserTransferFixture(t)
	data := bytes.Repeat([]byte("0123456789abcdef"), 1<<16+1) // over 1 MiB
	n := 0
	open := func() (string, *browserUpload) {
		t.Helper()
		n++
		transfer := browserTransferCreate(t, d, a, "browser_stream_"+strconv.Itoa(n), data)
		upload, code := browserTransferOpen(t, d, a, transfer.ID, 0)
		if code != "" {
			t.Fatal(code)
		}
		t.Cleanup(func() { _ = upload.Close() })
		return transfer.ID, upload
	}
	end := func(upload *browserUpload) browserUploadEvent {
		t.Helper()
		for {
			if event := browserTransferEvent(t, upload); event.Event == eventUploadEnd {
				return event
			}
		}
	}

	id, upload := open()
	for offset := 0; offset < len(data); offset += 60000 {
		if err := upload.receive(int64(offset), data[offset:min(offset+60000, len(data))]); err != nil {
			t.Fatal(err)
		}
	}
	if event := end(upload); event.Error != "" || event.Written != int64(len(data)) {
		t.Fatalf("end %+v", event)
	}
	if out := browserTransferCall(t, d, a, map[string]any{"action": "complete", "transfer_id": id}); out.ErrorCode != "" {
		t.Fatal(out.ErrorCode)
	}

	_, upload = open()
	for name, frame := range map[string]struct {
		offset int64
		data   []byte
	}{"a gap": {5, data[:3]}, "beyond the file": {0, append(data[:len(data):len(data)], 'x')}, "beyond the window": {0, make([]byte, BrowserUploadWindow+1)}} {
		if err := upload.receive(frame.offset, frame.data); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if out := browserTransferCall(t, d, a, map[string]any{"action": "cancel", "transfer_id": upload.id}); out.ErrorCode != "" {
		t.Fatal(out.ErrorCode)
	}
	if event := end(upload); event.Error != "canceled" {
		t.Fatalf("canceled upload ended %+v", event)
	}
	// Frames sent before the browser knew: an error here would end its terminal's connection.
	for _, offset := range []int64{0, 3} {
		if err := upload.receive(offset, data[:3]); err != nil {
			t.Fatalf("a late frame at %d: %v", offset, err)
		}
	}

	browserUploadIdle = 50 * time.Millisecond
	id, upload = open()
	if err := upload.receive(0, data[:9]); err != nil {
		t.Fatal(err)
	}
	if event := end(upload); event.Error != "delivery_timeout" {
		t.Fatalf("quiet upload ended %+v", event)
	}
	browserUploadIdle = idle
	if code := browserTransferStream(t, d, a, id, 9, data[9:]); code != "" {
		t.Fatalf("resume after a quiet spell: %q", code)
	}

	browserUploadCheck = 10 * time.Millisecond
	_, upload = open()
	if err := d.config.Sessions.Detach(a.SessionID, a.BrowserAttachmentID); err != nil {
		t.Fatal(err)
	}
	if event := end(upload); event.Error != "not_found_or_forbidden" {
		t.Fatalf("an upload outlived its attachment: %+v", event)
	}
	if d.browserUploads.Load() != 0 {
		for deadline := time.Now().Add(5 * time.Second); d.browserUploads.Load() != 0; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d uploads still counted", d.browserUploads.Load())
			}
		}
	}
}
