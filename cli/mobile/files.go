//go:build linux

package mobile

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/sendlist"
	"github.com/pinksaucepasta/paperboat/cli/internal/storedmanifest"
	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// The device's Paperboat Inbox: files received from machines, in the app's private storage until Kotlin
// moves them to the phone's Downloads/Paperboat (SavedFiles.kt); a computer's go there at once (inbox.DefaultPath).
// inboxDir is the current account's received files (Inbox/<slot>: the Android FileProvider shares Inbox/ and below).
func (c *Core) inboxDir() string { return filepath.Join(c.dataDir, "Inbox", c.slot) }

func (c *Core) inboxPath(arguments) (any, error) {
	return map[string]any{"path": c.inboxDir()}, nil
}

func (c *Core) inboxList(arguments) (any, error) {
	entries, err := os.ReadDir(c.inboxDir())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, failure("inbox", "Paperboat could not read this phone's Inbox. Restart the app.", err)
	}
	files := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !entry.Type().IsRegular() {
			continue // staging files and receipts are not received files yet
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		file := map[string]any{"id": name, "name": name, "size": info.Size(), "receivedAt": info.ModTime().UTC().Format(time.RFC3339)}
		if kind := mime.TypeByExtension(filepath.Ext(name)); kind != "" {
			file["mime"] = kind
		}
		files = append(files, file)
	}
	sort.Slice(files, func(i, j int) bool { return files[i]["receivedAt"].(string) > files[j]["receivedAt"].(string) })
	out := map[string]any{"files": files, "receiving": c.receiving()}
	c.mu.Lock()
	if c.receiveFailure != "" {
		out["error"] = c.receiveFailure
	}
	c.mu.Unlock()
	return out, nil
}

// inboxFile resolves an inbox id to its path, refusing anything outside the inbox.
func (c *Core) inboxFile(id string) (string, error) {
	if id == "" || id != filepath.Base(id) || strings.HasPrefix(id, ".") {
		return "", failure("not_found", "This file is no longer in the Inbox.", nil)
	}
	path := filepath.Join(c.inboxDir(), id)
	if _, err := os.Stat(path); err != nil {
		return "", failure("not_found", "This file is no longer in the Inbox.", err)
	}
	return path, nil
}

func (c *Core) inboxDelete(a arguments) (any, error) {
	path, err := c.inboxFile(a.str("id"))
	if err != nil {
		return nil, err
	}
	if err := os.Remove(path); err != nil {
		return nil, failure("inbox", "Paperboat could not delete this file. Try again.", err)
	}
	c.emit("inbox", map[string]any{})
	return nil, nil
}

// Sending files from the device to a machine's Inbox. The flow is `pb send`'s (cli/cmd/pb/send_command.go:45-387)
// run in-process: prepare (inbox request, mode and descriptor in one call), wait for a teammate's approval, open one
// native transfer lease on this device's peer client, and SendBatch, resuming the same batch after a cut and renewing
// the descriptor when it expires. The device sends as its own endpoint: the source id is its cli session.

const (
	maxSendFiles       = 100                    // one pick; the server's policy may allow fewer
	maxTransfers       = 100                    // sends kept at once: running, waiting for a place, or failed and waiting for Retry (each holds open files)
	maxSends           = 4                      // sends to machines running at once; more wait for a place
	transferEventEvery = 100 * time.Millisecond // progress events at most 10/s
	approvalPoll       = 2 * time.Second
	offlinePoll        = 5 * time.Second
	sendAttempts       = 5 // resumes of one batch after cuts, each after the client's own 32-minute recovery window
)

// Seams for tests, which run a send without a peer network.
var (
	prepareSendLease = func(ctx context.Context, s *session, info resolver.ConnectInfo, operationID string) (tunnel.DirectTransferStreamOpener, error) {
		return s.tunnel.PrepareNativeFileTransfer(ctx, info, operationID)
	}
	// The paths are where the machine published the files, in the order of sources.
	sendBatch = func(ctx context.Context, native *filetransfer.NativeClient, batchID, sessionID string, sources []filetransfer.Source) ([]string, error) {
		batch, err := native.SendBatch(ctx, batchID, sessionID, sources)
		return batch.Paths, err
	}
)

// transfer is one send from the device to a machine's Inbox, or to another phone (appID, files_phones.go). Its batch,
// request and operation ids stay the same across retries, so a retry resumes the receiver's durable offsets and
// re-reads the same inbox request.
type transfer struct {
	id, machineID, name string
	batchID, requestID  string
	operationID         string
	appID               string   // the phone it is for; machineID is empty then
	holder              string   // the machine that holds a phone's files, kept between attempts once it has bytes
	note                string   // what the "done" event says: where a closed phone's files wait (mu)
	paths               []string // where a machine put the sent files, on the "done" event (mu)
	// incoming: a download from a machine's Inbox (files_remote.go) of fileID, not a send.
	incoming bool
	fileID   string
	path     string     // of a file inside the folder fileID names, "" for the file itself
	stage    string     // the download's temp file in the Inbox, kept between attempts to resume it (mu)
	saved    string     // the Inbox name the finished download got, which differs from name when that was taken (mu)
	etag     string     // the version of the machine's file its bytes belong to (mu)
	files    []*os.File // nil where folders has the entry
	folders  map[int]sendFile
	openFile func(uri string) (int, error) // of a file in a folder
	sources  []filetransfer.Source
	size     int64
	list     *sealedSend // requestID as the servers hear of it, made on the first attempt

	// later: a send to a computer that is offline (files_later.go). It has no files of its own; arrived are those it got.
	later   *laterSend
	arrived map[string]bool
	shownAs *transfer // whose events the upload of a laterSend sends

	mu       sync.Mutex
	cancel   context.CancelFunc // set while running
	leave    func()             // gives up its place among the sends that run at once; only its own run uses it
	sent     map[string]int64   // committed bytes per receiver transfer id
	lastSent time.Time
	stopped  string // why the core cancelled it (a workspace switch), shown on its "cancelled" event
}

type sendFile struct {
	FD   int    `json:"fd"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	// Folder is what a picked folder holds, not nil for a folder, which has no FD: its files are opened one at a time.
	Folder []sendFolderEntry `json:"folder"`
}

type sendFolderEntry struct {
	Path string `json:"path"` // slash-separated, inside the folder
	URI  string `json:"uri"`  // "" for a folder
	Size int64  `json:"size"`
}

// SendFiles sends files (fds detached by Kotlin; this call owns them from here) to a machine's Inbox and returns
// {"transferId"} at once, as the contract's files.send; progress arrives as transfer events.
func (c *Core) SendFiles(machineID, filesJSON string) (string, error) {
	return c.sendFiles(&transfer{machineID: machineID}, filesJSON)
}

// sendFiles starts t, which names only its destination yet.
func (c *Core) sendFiles(t *transfer, filesJSON string) (string, error) {
	if err := c.openFiles(t, filesJSON); err != nil {
		return "", err
	}
	if err := c.startSends([]*transfer{t}); err != nil {
		return "", err
	}
	out, _ := json.Marshal(map[string]string{"transferId": t.id})
	return string(out), nil
}

// openFiles gives t its files, name and ids.
func (c *Core) openFiles(t *transfer, filesJSON string) error {
	var picked []sendFile
	if err := json.Unmarshal([]byte(filesJSON), &picked); err != nil || len(picked) == 0 {
		closeFDs(picked)
		return encodeError(failure("invalid_request", "Choose at least one file to send.", err))
	}
	if t.machineID == "" && t.appID == "" || len(picked) > maxSendFiles {
		closeFDs(picked)
		return encodeError(failure("invalid_request", fmt.Sprintf("Choose a machine and at most %d files.", maxSendFiles), nil))
	}
	t.id, t.sent = "x_"+uuid.NewString(), map[string]int64{}
	t.folders, t.openFile = map[int]sendFile{}, c.platform.OpenFile
	t.newRequest()
	for _, f := range picked {
		name := strings.TrimSpace(f.Name)
		if f.Folder == nil && f.FD < 0 || name == "" || name != filepath.Base(name) || strings.HasPrefix(name, ".") || len(name) > 255 {
			closeFDs(picked)
			return encodeError(failure("invalid_request", "One of the files has a name Paperboat cannot send. Rename it and try again.", nil))
		}
	}
	// Wrapped only once every entry is valid: an *os.File closes its fd when collected, so no fd gets two owners.
	for _, f := range picked {
		if f.Folder == nil {
			t.files = append(t.files, os.NewFile(uintptr(f.FD), strings.TrimSpace(f.Name)))
			continue
		}
		t.folders[len(t.files)] = f
		t.files = append(t.files, nil)
	}
	if t.appID != "" && len(t.folders) > 0 {
		t.closeFiles()
		return encodeError(failure("refused", "A phone receives files, not folders. Send the files inside the folder, or a zip of it.", nil))
	}
	batchID, err := filetransfer.NewBatchID()
	if err != nil {
		t.closeFiles()
		return c.encode("files", failure("internal", "Paperboat could not start this send. Try again.", err))
	}
	t.batchID = batchID
	t.name = strings.TrimSpace(picked[0].Name)
	if len(t.files) > 1 {
		t.name = fmt.Sprintf("%s and %d more", t.name, len(t.files)-1)
	}
	return nil
}

// startSends registers and runs sends that have their files, all or none; it closes the files of those it refuses.
func (c *Core) startSends(sends []*transfer) error {
	refuse := func(err error) error {
		for _, t := range sends {
			t.closeFiles()
		}
		return err
	}
	s, err := c.currentSession() // a send belongs to the signed-in session; signed out, nothing is kept
	if err != nil {
		return refuse(c.encode("files", err))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.transfers)+len(sends) > maxTransfers {
		return refuse(encodeError(failure("busy", "Too many sends are open. Finish or cancel one first.", nil)))
	}
	for _, other := range c.transfers {
		for _, t := range sends {
			if !other.incoming && other.machineID == t.machineID && other.appID == t.appID && other.running() {
				return refuse(encodeError(failure("busy", "A send to this machine is still running. Wait for it to finish.", nil)))
			}
		}
	}
	for _, t := range sends {
		ctx, cancel, err := c.addTransfer(s, t)
		if err != nil { // the first one's: nothing changes while c.mu is held
			return refuse(encodeError(err))
		}
		go c.runClaimed(ctx, cancel, t)
	}
	return nil
}

// closeFDs closes fds that were never wrapped: they belong to Go from the call on, sent or not.
func closeFDs(files []sendFile) {
	for _, f := range files {
		if f.Folder == nil && f.FD >= 0 {
			_ = syscall.Close(f.FD)
		}
	}
}

// newRequest gives the send fresh inbox request ids (the first try, or a retry after the request expired).
func (t *transfer) newRequest() {
	t.requestID, t.operationID, t.list = "request_"+uuid.NewString(), uuid.NewString(), nil
}

func (t *transfer) running() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cancel != nil
}

func (t *transfer) closeFiles() {
	t.dropStage()
	if t.later != nil {
		t.later.drop(t)
	}
	for _, f := range t.files {
		if f != nil {
			_ = f.Close()
		}
	}
	for _, source := range t.sources {
		if source.Folder != nil {
			_ = source.Reader.(io.Closer).Close()
		}
	}
}

// startTransfer runs t again (Retry), unless it is no longer registered (Cancel, a switch or sign-out dropped it and
// closed its files since it was looked up) or already running; it says whether it started.
func (c *Core) startTransfer(t *transfer) bool {
	c.mu.Lock()
	ctx, cancel, ok := c.claim(t)
	c.mu.Unlock()
	if ok {
		go c.runClaimed(ctx, cancel, t)
	}
	return ok
}

// addTransfer registers t for session s and marks it running in one step, refusing when s is gone or signing out
// (nothing registers for a session sign-out already swept, so no batch outlives its account). A switch or sign-out
// takes the registered transfers under c.mu and cancels the running ones, so it either finds t and cancels it, or came
// first and t runs wholly under the new selection, where the server authorizes its machine again. The caller holds
// c.mu, then starts runClaimed.
func (c *Core) addTransfer(s *session, t *transfer) (context.Context, context.CancelFunc, error) {
	if c.session != s || c.signingOut {
		return nil, nil, failure("signed_out", "This phone signed out. Sign in again.", nil)
	}
	c.transfers[t.id] = t
	ctx, cancel, _ := c.claim(t)
	return ctx, cancel, nil
}

// claim marks a registered, idle t running. The caller holds c.mu.
func (c *Core) claim(t *transfer) (context.Context, context.CancelFunc, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if c.transfers[t.id] != t || t.cancel != nil {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(c.lifetime)
	t.cancel = cancel
	return ctx, cancel, true
}

// runClaimed runs a claimed transfer and reports how it ended.
func (c *Core) runClaimed(ctx context.Context, cancel context.CancelFunc, t *transfer) {
	run := c.runTransfer
	switch {
	case t.incoming:
		run = c.runDownload
	case t.appID != "":
		run = c.runPhoneTransfer
	case t.later != nil:
		run = c.runLater
	}
	err := run(ctx, t)
	t.mu.Lock()
	// stopped is set before a switch's or sign-out's cancel, so a cancel landing as run returns still counts.
	why, note := t.stopped, t.note
	t.mu.Unlock()
	cancelled := ctx.Err() != nil || why != ""
	cancel()
	switch {
	case err == nil:
		c.succeeded("files")
		c.forgetTransfer(t)
		c.transferEvent(t, "done", t.size, note)
	case cancelled:
		c.forgetTransfer(t)
		c.transferEvent(t, "cancelled", t.committed(), why)
	default:
		// Kept with its open files so Retry resumes the same batch; Cancel or sign-out frees it.
		var u *userError
		if !errors.As(err, &u) {
			err = failure("network", "The transfer stopped. Tap Retry.", err)
		}
		c.transferEvent(t, "failed", t.committed(), c.shown("files", err).text())
	}
	t.mu.Lock()
	t.cancel = nil // only now may Retry start it again, so its events follow this one
	t.mu.Unlock()
}

func (c *Core) forgetTransfer(t *transfer) {
	c.mu.Lock()
	if c.transfers[t.id] == t {
		delete(c.transfers, t.id)
	}
	c.mu.Unlock()
	t.closeFiles()
}

func (c *Core) transferEvent(t *transfer, state string, sent int64, message string) {
	t.mu.Lock()
	size, saved, paths := t.size, t.saved, t.paths
	t.mu.Unlock()
	as := t
	if t.shownAs != nil {
		as = t.shownAs
	}
	fields := map[string]any{"transferId": as.id, "machineId": as.machineID, "name": t.name, "sent": sent, "size": size, "state": state}
	if t.incoming && state == "done" && saved != "" {
		fields["inboxId"] = saved // the app opens a tapped file once it is saved
	}
	if message != "" {
		fields["message"] = message
	}
	if state == "done" && len(paths) > 0 {
		fields["paths"] = paths
	}
	if t.incoming {
		fields["incoming"] = true
	} else if t.appID != "" {
		fields["appId"] = t.appID // no path: the carrier reaches the machine that holds the files, not the phone
	} else if state == "sending" || state == "done" {
		if path := c.carrier(t.machineID); path != "" {
			fields["path"] = path
		}
	}
	c.emitTransfer(fields)
}

func (t *transfer) committed() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	var total int64
	for _, n := range t.sent {
		total += n
	}
	return min(total, t.size)
}

// progress records one receiver-confirmed offset and reports it at most every transferEventEvery.
func (c *Core) progress(t *transfer, transferID string, offset int64) {
	t.mu.Lock()
	t.sent[transferID] = max(t.sent[transferID], offset)
	now := time.Now()
	due := now.Sub(t.lastSent) >= transferEventEvery
	if due {
		t.lastSent = now
	}
	t.mu.Unlock()
	if due {
		c.transferEvent(t, "sending", t.committed(), "")
	}
}

// takePlace waits until fewer than maxSends sends run. Those to phones run one at a time: they all go to one machine,
// which takes two batches at once.
func (c *Core) takePlace(ctx context.Context, t *transfer) error {
	places := c.sends
	if t.appID != "" {
		places = c.phoneSends
	}
	select {
	case places <- struct{}{}:
	default:
		c.transferEvent(t, "waiting", t.committed(), "Waiting for other sends to finish.")
		select {
		case places <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	t.leave = sync.OnceFunc(func() { <-places })
	return nil
}

// takesFiles is why machine takes no files from this person, or nil.
func takesFiles(machine api.UserMachine) error {
	if machine.PolicyOff("files") || !machine.Capabilities.FileReceive.Configured {
		return failure("forbidden", "Your access rules do not allow sending files to "+machine.Alias+". Ask the workspace owner.", nil)
	}
	return nil
}

func (c *Core) runTransfer(ctx context.Context, t *transfer) error {
	c.transferEvent(t, "preparing", 0, "")
	if err := c.takePlace(ctx, t); err != nil {
		return err
	}
	defer func() { t.leave() }()
	s, err := c.currentSession()
	if err != nil {
		return err
	}
	client, err := c.client(s)
	if err != nil {
		return err
	}
	machine, err := withStepTimeout(ctx, func(ctx context.Context) (api.UserMachine, error) { return client.GetUserMachine(ctx, t.machineID) })
	if err != nil {
		return apiFailure("Paperboat could not find this machine", err)
	}
	if err := takesFiles(machine); err != nil {
		return err
	}
	if err := t.hash(machine.Platform); err != nil {
		return err
	}
	source := s.profile.MachineID
	files := make([]api.TeamInboxFile, len(t.sources))
	for i, src := range t.sources {
		files[i] = api.TeamInboxFile{Basename: src.Basename, Size: src.Size, SHA256: hex.EncodeToString(src.SHA256[:]), Directory: src.Folder != nil}
	}
	var prepared api.SendPrepareResponse
	err = c.whileOffline(ctx, t, machine.Alias, true, func() error {
		if client, err = c.client(s); err != nil {
			return err
		}
		prepared, err = withStepTimeout(ctx, func(ctx context.Context) (api.SendPrepareResponse, error) {
			if t.list == nil { // sealed once: a retry after a lost answer sends the same bytes
				if t.list, err = sealSend(ctx, client, api.SendPrepareRequest{DestinationMachineID: machine.ID, SourceMachineID: source, RequestID: t.requestID, OperationID: t.operationID, BatchID: t.batchID, DeclaredBytes: t.size}, files); err != nil {
					return api.SendPrepareResponse{}, err
				}
			}
			request := t.list.request
			request.ExpiresAt = serverclock.Now().UTC().Add(10 * time.Minute)
			return client.PrepareSend(ctx, request)
		})
		return err
	})
	if err != nil {
		var refused *api.APIError
		if errors.As(err, &refused) && refused.Code == "send_mode_changed" {
			t.newRequest() // Retry asks for the send mode again
		}
		return sendFailure(machine.Alias, err)
	}
	request := prepared.Request
	if request.Status == "consumed" {
		request.Status = "approved" // a retry after a lost answer: the first call consumed the approval
	}
	asked := request.Status == "pending"
	if asked {
		t.leave() // an answer can take long
	}
	for request.Status == "pending" {
		c.transferEvent(t, "waiting", 0, "Waiting for the owner of "+machine.Alias+" to accept these files.")
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(approvalPoll):
		}
		if client, err = c.client(s); err != nil {
			return err
		}
		if request, err = withStepTimeout(ctx, func(ctx context.Context) (api.TeamInboxRequest, error) {
			return client.TeamInboxRequest(ctx, request.RequestID)
		}); err != nil {
			return sendFailure(machine.Alias, err)
		}
	}
	switch request.Status {
	case "approved", "not_required":
	case "declined":
		return failure("declined", "The owner of "+machine.Alias+" declined these files.", nil)
	default:
		t.newRequest()
		return failure("expired", "The request to send to "+machine.Alias+" expired. Tap Retry to ask again.", nil)
	}
	if asked {
		if err := c.takePlace(ctx, t); err != nil {
			return err
		}
	}
	requestID, digest := request.RequestID, request.ManifestDigest
	if request.Status == "not_required" {
		requestID, digest = "", ""
	}
	mode := prepared.FileTransferMode
	if mode == "" {
		mode = "automatic"
	}
	declared := api.TransferDeclaration{Mode: mode, Bytes: t.size}
	to := sendTarget{machine: machine, name: machine.Alias, source: source, destination: machine.ID, mode: mode, first: prepared.Descriptor, approved: t.list.approved}
	to.describe = func(ctx context.Context) (api.FileTransfer, error) {
		client, err := c.client(s)
		if err != nil {
			return api.FileTransfer{}, err
		}
		return client.MachineFileTransferDescriptorForRequest(ctx, machine.ID, source, "", requestID, digest, declared)
	}
	if err := c.upload(ctx, s, t, to); err != nil {
		return err
	}
	if request.Status == "approved" {
		if client, err := c.client(s); err == nil {
			_ = client.CompleteTeamInboxRequest(ctx, request.RequestID, request.ManifestDigest) // the files arrived; a lost receipt only delays the recipient's notice
		}
	}
	return nil
}

// sealedSend is a send as Paperboat's servers hear of it, and what shows the receiving machine that it is the approved one.
type sealedSend struct {
	request  api.SendPrepareRequest
	approved filetransfer.ApprovedList
}

// sealSend prepares request for files: an own machine gets their number and size, a teammate's also the list, sealed. An
// app has no machine identity, so it signs the seal with a key it makes for this send.
func sealSend(ctx context.Context, client *api.Client, request api.SendPrepareRequest, files []api.TeamInboxFile) (*sealedSend, error) {
	mode, err := client.TeamInboxSendMode(ctx, request.SourceMachineID, request.DestinationMachineID, "")
	if err != nil {
		return nil, err
	}
	if mode.Own {
		sendlist.Count(&request, files)
		return &sealedSend{request: request}, nil
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	key, _, err := sendlist.Seal(ctx, &request, files, mode.HostKeys, sendlist.Signer{Public: public, Sign: func(message []byte) []byte { return ed25519.Sign(private, message) }})
	if err != nil {
		return nil, err
	}
	defer clear(key)
	manifestKey, err := storedmanifest.ManifestKey(key)
	return &sealedSend{request, filetransfer.ApprovedList{SealedManifest: request.SealedManifest, ManifestKey: manifestKey}}, err
}

// sendTarget is where an upload goes: the machine it dials, who gets the files, and how it is authorized.
type sendTarget struct {
	machine             api.UserMachine
	name                string // who gets the files, for the screen: the machine, or the phone it holds them for
	source, destination string // the bindings every descriptor must repeat
	sessionID           string // the delivery the machine holds for a phone; "" is the machine's own Inbox
	mode                string
	first               *api.FileTransfer         // a descriptor already at hand
	approved            filetransfer.ApprovedList // the list a teammate approved; empty for an own machine
	describe            func(context.Context) (api.FileTransfer, error)
}

// failure is a refused step in words: a machine that is offline is the one dialed, everything else is about who gets
// the files.
func (to sendTarget) failure(err error) error {
	var refused *api.APIError
	if errors.As(err, &refused) && refused.Code == "machine_offline" {
		return sendFailure(to.machine.Alias, err)
	}
	return sendFailure(to.name, err)
}

// upload sends t's files over one native lease, resuming the same batch after a cut and renewing the descriptor when it
// expires.
func (c *Core) upload(ctx context.Context, s *session, t *transfer, to sendTarget) error {
	machine := to.machine
	var accessSessions []string
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if client, err := c.client(s); err == nil && len(accessSessions) > 0 {
			_ = client.ReleaseFileTransferSessions(releaseCtx, accessSessions)
		}
	}()
	descriptorFor := func(ctx context.Context) (api.FileTransfer, error) {
		var out api.FileTransfer
		err := c.whileOffline(ctx, t, machine.Alias, false, func() (err error) {
			out, err = withStepTimeout(ctx, to.describe)
			return err
		})
		return out, err
	}
	first := to.first
	if first == nil {
		descriptor, err := descriptorFor(ctx)
		if err != nil {
			return to.failure(err)
		}
		first = &descriptor
	}
	grantFor := func(ctx context.Context, d api.FileTransfer) (filetransfer.NativeGrant, error) {
		if d.Endpoint != first.Endpoint || d.SourceMachineID != to.source || d.DestinationMachineID != to.destination || d.Policy != first.Policy || d.Auth.Method != "bearer" || d.Auth.Token == "" || !d.Auth.ExpiresAt.After(serverclock.Now()) {
			return filetransfer.NativeGrant{}, failure("server", "Paperboat returned a different authorization for this send. Tap Retry.", nil)
		}
		accessSessions = append(accessSessions, d.Auth.AccessSessionID)
		info := resolver.ConnectInfo{TargetKind: "machine", MachineID: machine.ID, MachineGeneration: uint64(max(machine.InstallationGeneration, 0)), Terminal: &resolver.TerminalTarget{EnvironmentID: machine.EnvironmentID, Auth: resolver.AuthTarget{Method: "bearer", Token: d.Auth.Token, ExpiresAt: d.Auth.ExpiresAt.UTC().Format(time.RFC3339Nano), ResourceID: d.Auth.AccessSessionID}}}
		opener, err := withStepTimeout(ctx, func(ctx context.Context) (tunnel.DirectTransferStreamOpener, error) {
			return prepareSendLease(ctx, s, info, t.batchID)
		})
		if err != nil {
			return filetransfer.NativeGrant{}, unreachable(s, machine.ID, machine.Alias, "Tap Retry when the network is back.", err)
		}
		lease, ok := opener.(interface {
			OpenTransferStream(context.Context) (net.Conn, error)
			Close() error
		})
		if !ok {
			return filetransfer.NativeGrant{}, failure("internal", "Paperboat could not start this send. Restart the app.", nil)
		}
		policy := d.Policy
		return filetransfer.NativeGrant{Endpoint: d.Endpoint, Auth: filetransfer.Auth{Token: d.Auth.Token, ExpiresAt: d.Auth.ExpiresAt}, Binding: filetransfer.Binding{SourceMachineID: d.SourceMachineID, DestinationMachineID: d.DestinationMachineID, InitiatingUserID: d.InitiatingUserID},
			Policy: filetransfer.Policy{Revision: policy.Revision, MaxBatchFiles: policy.MaxBatchFiles, MaxConcurrentTransfers: policy.MaxConcurrentTransfers, RetentionSeconds: policy.RetentionSeconds, DeliveryTimeoutSeconds: policy.DeliveryTimeoutSeconds, MaxPendingSpoolBytes: policy.MaxPendingSpoolBytes}, Lease: lease}, nil
	}
	limits := filetransfer.Limits{MaxFileBytes: 1 << 40, MaxBatchFiles: first.Policy.MaxBatchFiles, MaxBatchBytes: 1 << 40}
	if to.mode == "automatic" {
		bound, _ := first.Policy.Bounds()
		limits.MaxFileBytes, limits.MaxBatchBytes = min(bound, filetransfer.AutomaticLimit), min(bound, filetransfer.AutomaticLimit)
	}
	if err := filetransfer.ValidateSources(t.sources, limits); err != nil {
		return failure("too_large", "These files are more than "+to.name+" accepts in one send. Send fewer or smaller files.", err)
	}
	initial, err := grantFor(ctx, *first)
	if err != nil {
		return err
	}
	native, err := filetransfer.NewRenewableNativeClient(initial, func(ctx context.Context) (filetransfer.NativeGrant, error) {
		fresh, err := descriptorFor(ctx)
		if err != nil {
			return filetransfer.NativeGrant{}, to.failure(err)
		}
		return grantFor(ctx, fresh)
	})
	if err != nil {
		_ = initial.Lease.Close()
		return failure("internal", "Paperboat could not start this send. Try again.", err)
	}
	defer native.Close()
	native.DestinationName, native.Approved = machine.Alias, to.approved
	native.Held = to.sessionID != "" // the machine keeps them for the phone: no receipt to wait for
	// Bytes must start flowing within sendStart; waiting for a path or a busy receiver has no end of its own. The first
	// committed offset (one MiB handed over) ends this bound, and the client's own stall timer takes over.
	sendCtx, cut := context.WithCancel(ctx)
	defer cut()
	noBytes := time.AfterFunc(sendStart, cut)
	defer noBytes.Stop()
	native.Committed = func(id string, offset int64) { noBytes.Stop(); c.progress(t, id, offset) }
	native.Waiting = func(message string) { c.transferEvent(t, "waiting", t.committed(), message) }
	c.transferEvent(t, "sending", t.committed(), "")
	for attempt := 1; ; attempt++ {
		var paths []string
		paths, err = sendBatch(sendCtx, native, t.batchID, to.sessionID, t.sources)
		if err == nil && to.sessionID == "" { // a phone's files are held, not published
			t.mu.Lock()
			t.paths = paths
			t.mu.Unlock()
		}
		var resume *filetransfer.ResumeRequiredError
		if err == nil || sendCtx.Err() != nil || !errors.As(err, &resume) || attempt == sendAttempts {
			break
		}
		c.transferEvent(t, "waiting", t.committed(), "The connection to "+machine.Alias+" dropped; resuming.")
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if sendCtx.Err() != nil { // no byte moved within sendStart
			return unreachable(s, machine.ID, machine.Alias, "Check that it is online, then tap Retry.", context.DeadlineExceeded)
		}
		var u *userError
		if errors.As(err, &u) {
			return err
		}
		return connectFailure(s.tunnel.NativeTransport(), machine.ID, "The send to "+machine.Alias+" stopped", "Tap Retry to continue where it left off.", err)
	}
	return nil
}

// hash reads each file once for its size and SHA-256 (the receiver checks both) and rewinds it for sending. A retry
// reuses the result, so the files must not change in between, as with `pb send` (filetransfer.Prepare).
func (t *transfer) hash(platform string) error {
	if t.sources != nil {
		return nil
	}
	sources := make([]filetransfer.Source, len(t.files))
	var total int64
	for i, f := range t.files {
		if folder, ok := t.folders[i]; ok {
			source, err := t.folder(platform, folder)
			if err != nil {
				for _, done := range sources[:i] {
					if done.Folder != nil {
						_ = done.Reader.(io.Closer).Close()
					}
				}
				return err
			}
			sources[i], total = source, total+source.Size
			continue
		}
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			return failure("invalid_request", f.Name()+" cannot be read as a file. Pick it again.", err)
		}
		digest := sha256.New()
		size, err := io.Copy(digest, f)
		if err == nil {
			_, err = f.Seek(0, io.SeekStart)
		}
		if err != nil {
			return failure("invalid_request", "Paperboat could not read "+f.Name()+". Pick it again.", err)
		}
		sources[i] = filetransfer.Source{Basename: transfername.Receivable(platform, f.Name()), Size: size}
		copy(sources[i].SHA256[:], digest.Sum(nil))
		sources[i].Reader = f
		total += size
	}
	t.mu.Lock()
	t.sources, t.size = sources, total
	t.mu.Unlock()
	return nil
}

// folder lays a picked folder out as pb send does and reads it once for its hash. Its files are opened as they are reached:
// a phone has too few descriptors to hold them all.
func (t *transfer) folder(platform string, picked sendFile) (filetransfer.Source, error) {
	name := strings.TrimSpace(picked.Name)
	entries, uris := make([]transfername.FolderEntry, len(picked.Folder)), make(map[string]string, len(picked.Folder))
	for i, entry := range picked.Folder {
		entries[i] = transfername.FolderEntry{Path: entry.Path, Dir: entry.URI == "", Size: entry.Size}
		uris[entry.Path] = entry.URI
	}
	if _, err := transfername.LayoutFolder(platform, name, entries); err != nil {
		return filetransfer.Source{}, failure("refused", err.Error(), nil)
	}
	source, err := filetransfer.PickedFolder(platform, name, entries, func(path string) (*os.File, error) {
		fd, err := t.openFile(uris[path])
		if err != nil {
			return nil, err
		}
		return os.NewFile(uintptr(fd), path), nil
	}, 1<<40)
	var changed *filetransfer.SourceChangedError
	if errors.As(err, &changed) {
		return source, failure("invalid_request", changed.Path+" in "+name+" changed or cannot be read as a file. Choose the folder again.", err)
	}
	if err != nil {
		return source, failure("invalid_request", "Paperboat could not read all of "+name+". Choose the folder again.", err)
	}
	return source, nil
}

// whileOffline repeats call while the destination is offline, as `pb send` does (retryWhileMachineOffline), telling
// the screen why it waits; it gives up after ten minutes. leave lets another send run meanwhile: before the upload only,
// which may renew its descriptor on another goroutine.
func (c *Core) whileOffline(ctx context.Context, t *transfer, alias string, leave bool, call func() error) error {
	deadline := time.Now().Add(10 * time.Minute)
	for {
		err := call()
		var refused *api.APIError
		if err == nil || !errors.As(err, &refused) || refused.Code != "machine_offline" || time.Now().After(deadline) {
			return err
		}
		if leave {
			t.leave()
		}
		c.transferEvent(t, "waiting", t.committed(), alias+" is offline. The send starts when it is back.")
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(offlinePoll):
		}
		if leave {
			if err := c.takePlace(ctx, t); err != nil {
				return err
			}
		}
	}
}

// sendFailure names what went wrong with a send in words for the screen.
func sendFailure(alias string, err error) error {
	var u *userError
	if errors.As(err, &u) || errors.Is(err, context.Canceled) {
		return err
	}
	var refused *api.APIError
	if errors.As(err, &refused) {
		switch refused.Code {
		case "machine_offline":
			if refused.Details["no_team_storage"] == true {
				return failure("offline", alias+" is offline. Tap Retry when it is back. A team owner or admin can connect storage for the team; files sent from a computer then wait there.", err)
			}
			return failure("offline", alias+" is offline. Tap Retry when it is back.", err)
		case "app_delivery_limit":
			return failure("refused", "Too many sends already wait for "+alias+". Open Paperboat on it to receive them, then tap Retry.", err)
		case "transfer_too_large":
			return failure("too_large", "These files are larger than Automatic sends allow. Send fewer at a time, or turn on Unlimited in the console.", err)
		case "send_mode_changed":
			return failure("refused", "The machine changed during this send. Tap Retry.", err)
		case "team_inbox_declined":
			return failure("declined", "The owner of "+alias+" declined these files.", err)
		}
	}
	return apiFailure("Paperboat could not send to "+alias, err)
}

func (c *Core) transferCancel(a arguments) (any, error) {
	c.mu.Lock()
	t := c.transfers[a.str("transferId")]
	c.mu.Unlock()
	if t == nil {
		return nil, nil
	}
	t.mu.Lock()
	cancel := t.cancel
	t.mu.Unlock()
	if cancel != nil {
		cancel() // the runner reports cancelled and frees the files
		return nil, nil
	}
	c.forgetTransfer(t)
	c.transferEvent(t, "cancelled", t.committed(), "")
	return nil, nil
}

func (c *Core) transferRetry(a arguments) (any, error) {
	c.mu.Lock()
	t := c.transfers[a.str("transferId")]
	c.mu.Unlock()
	if t == nil {
		return nil, failure("not_found", "This send is gone. Pick the files again.", nil)
	}
	if !c.startTransfer(t) && !t.running() { // cancelled since it was looked up
		return nil, failure("not_found", "This send is gone. Pick the files again.", nil)
	}
	return nil, nil
}

// cancelAllTransfers stops every send and download (sign-out, a workspace switch) and frees its files. A message is
// shown on each one's "cancelled" event, including those waiting for Retry; sign-out passes none.
func (c *Core) cancelAllTransfers(message string) {
	c.mu.Lock()
	transfers := c.transfers
	c.transfers = map[string]*transfer{}
	c.mu.Unlock()
	for _, t := range transfers {
		t.mu.Lock()
		cancel := t.cancel
		t.stopped = message
		t.mu.Unlock()
		if cancel != nil {
			cancel() // the runner sends the cancelled event
		} else if message != "" {
			c.transferEvent(t, "cancelled", t.committed(), message)
		}
		t.closeFiles()
	}
}
