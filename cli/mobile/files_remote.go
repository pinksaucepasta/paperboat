//go:build linux

package mobile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// The console's Files page (console/components/files/) on the device: a machine's Inbox (list, download into this
// device's Inbox, delete), the requests waiting for the user's answer, the transfers running between the user's
// machines, and the account's transfer mode. Every name and id from the server is untrusted: names are cleaned before
// they touch the file system, ids are checked before they go into a path.

const (
	maxInboxDeletes     = 200              // one selection; the console deletes as many
	maxDownloads        = 2                // Inbox downloads running at once; more wait for a slot
	downloadMinProgress = 64 << 10         // bytes a download must bring per downloadIdle, or it has stalled
	staleStaging        = 10 * time.Minute // a staging file untouched this long was left by a killed app
	maxTeamInboxRows    = 1000             // requests or transfers read across pages
	deleteTimeout       = 15 * time.Second
	removedMachineLabel = "a removed machine" // console aliasOf
)

// Bounds for the steps before bytes flow (vars so tests can shorten them). Each ends in an error that names its step.
var (
	inboxListTimeout = 30 * time.Second // the whole Inbox listing: credential, grant, stream, list read
	sendStep         = 30 * time.Second // one server call or stream preparation of a send
	sendStart        = 2 * time.Minute  // a send's first bytes after its stream is wanted; waiting for a path has no end of its own
)

// withStepTimeout runs one step of a send under sendStep.
func withStepTimeout[T any](ctx context.Context, step func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, sendStep)
	defer cancel()
	return step(ctx)
}

// untilDone returns fn's result, or ctx's error the moment ctx ends, so a layer that does not watch ctx cannot hold a
// step past its bound. A result that arrives late is handed to release. A step whose ctx already ended never starts: it
// would run on unwatched after the caller returned (reading credentials under the shared lock, say).
func untilDone[T any](ctx context.Context, fn func() (T, error), release func(T)) (T, error) {
	type result struct {
		v   T
		err error
	}
	if ctx.Err() != nil {
		var zero T
		return zero, context.Cause(ctx)
	}
	done := make(chan result, 1)
	go func() { v, err := fn(); done <- result{v, err} }()
	select {
	case r := <-done:
		return r.v, r.err
	case <-ctx.Done():
		go func() {
			if r := <-done; r.err == nil && release != nil {
				release(r.v)
			}
		}()
		var zero T
		return zero, context.Cause(ctx)
	}
}

// didNotAnswer is the error for a step of a machine's Inbox that ran out of time.
func didNotAnswer(step string, err error) error {
	return failure("network", step+": the machine did not answer in time. Check that it is online, then try again.", err)
}

// downloadIdle is the window in which a download must bring downloadMinProgress bytes (a var so tests can shorten it).
var downloadIdle = 30 * time.Second

// remoteFailure is filesFailure for the server's Files routes: the server's error code first, then its status.
func remoteFailure(step string, err error) error {
	var refused *api.APIError
	if errors.As(err, &refused) {
		switch refused.Code {
		case "machine_offline":
			return failure("machine_offline", step+": the machine is offline. Try again when it is back.", err)
		case "machine_unavailable": // online, but the server has no route (edge carrier) to it
			return failure("machine_unavailable", step+": the machine is connected, but Paperboat has no route to it right now. Try again in a minute.", err)
		case "machine_unreachable":
			return failure("machine_unavailable", step+": the machine did not answer. Try again in a minute.", err)
		case "machine_update_required":
			return failure("machine_update_required", step+": the machine runs an older Paperboat. Update Paperboat on it, then try again.", err)
		case "file_too_large":
			return failure("file_too_large", step+": the file is over 2 GiB, the most Paperboat moves from an Inbox. Copy it from the machine.", err)
		case "team_inbox_conflict":
			return failure("conflict", step+": the request changed or was already answered. Refresh and try again.", err)
		case "team_inbox_expired":
			return failure("expired", step+": the request expired. Ask the sender to send again.", err)
		case "team_inbox_revoked", "team_inbox_forbidden":
			return failure("forbidden", step+": you can no longer answer this request.", err)
		case "capability_disabled": // the machine's own answer
			return failure("machine_unavailable", step+": the machine has turned off receiving files.", err)
		case "inbox_unavailable":
			return failure("machine_unavailable", step+": the machine could not open its Inbox. Try again in a minute.", err)
		case "user_machine_not_found", "inbox_file_not_found", "team_inbox_request_not_found":
			return failure("not_found", step+". It was removed; refresh and try again.", err)
		}
	}
	if errors.Is(err, api.ErrMachineInboxTooLarge) {
		return failure("file_too_large", step+": the file is over 2 GiB, the most Paperboat moves from an Inbox. Copy it from the machine.", err)
	}
	if errors.Is(err, api.ErrMachineInboxInvalid) {
		return failure("server", step+". The answer was not valid; try again, and update the app if it repeats.", err)
	}
	return apiFailure(step, err)
}

// openInboxStream opens the native file stream to a machine for its Inbox (a var so tests run without a peer
// network); end releases it.
var openInboxStream = func(ctx context.Context, s *session, machineID string, grant api.AppDeliveryGrant) (open func(context.Context) (net.Conn, error), end func() error, err error) {
	desc := grant.Descriptor
	info := resolver.ConnectInfo{TargetKind: "machine", MachineID: machineID, MachineGeneration: uint64(max(grant.MachineGeneration, 0)), Terminal: &resolver.TerminalTarget{EnvironmentID: grant.EnvironmentID, Auth: resolver.AuthTarget{Method: "bearer", Token: desc.Auth.Token, ExpiresAt: desc.Auth.ExpiresAt.UTC().Format(time.RFC3339Nano), ResourceID: desc.Auth.AccessSessionID}}}
	opener, err := s.tunnel.PrepareNativeFileTransfer(ctx, info, grant.DeliveryID)
	if err != nil {
		return nil, nil, err
	}
	lease, ok := opener.(interface {
		OpenTransferStream(context.Context) (net.Conn, error)
		Close() error
	})
	if !ok {
		return nil, nil, errors.New("native transfer lease lacks ownership")
	}
	return lease.OpenTransferStream, lease.Close, nil
}

// machineInboxStream is a machine's Inbox reached the way a send reaches the machine: over the app's own native
// stream to it, direct or relayed, never through an edge. The server signs the stream and one single-use credential
// per operation (credentials, in the order of fileIDs); every request goes to the machine itself.
type machineInboxStream struct {
	http        *http.Client
	credentials []api.MachineInboxCredential
	end         func() error
}

func (c *Core) openMachineInbox(ctx context.Context, s *session, machineID, operation string, fileIDs []string, step string) (*machineInboxStream, error) {
	stream, err := untilDone(ctx, func() (*machineInboxStream, error) {
		return c.dialMachineInbox(ctx, s, machineID, operation, fileIDs, step)
	}, (*machineInboxStream).close)
	if err != nil && errors.Is(err, context.DeadlineExceeded) {
		return nil, didNotAnswer(step, err)
	}
	return stream, err
}

func (c *Core) dialMachineInbox(ctx context.Context, s *session, machineID, operation string, fileIDs []string, step string) (*machineInboxStream, error) {
	client, err := c.client(s)
	if err != nil {
		return nil, err
	}
	access, err := client.MachineInboxNative(ctx, machineID, operation, fileIDs)
	if err != nil {
		return nil, remoteFailure(step, err)
	}
	open, end, err := openInboxStream(ctx, s, machineID, access.Stream)
	if err != nil {
		return nil, connectFailure(s.tunnel.NativeTransport(), machineID, step, "Try again in a minute.", err)
	}
	transport, err := filetransfer.NewNativeRoundTripper(open)
	if err != nil {
		_ = end()
		return nil, failure("internal", step+". Restart the app.", err)
	}
	return &machineInboxStream{http: &http.Client{Transport: transport}, credentials: access.Credentials, end: end}, nil
}

func (m *machineInboxStream) close() {
	m.http.CloseIdleConnections()
	_ = m.end()
}

// nativeFailure is remoteFailure for a request to the machine itself: its refusal by code, else the path that broke.
func nativeFailure(s *session, machineID, step string, err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return didNotAnswer(step, err)
	}
	if errors.Is(err, api.ErrMachineInboxRefused) {
		return failure("expired", step+": the machine did not accept its authorization, which may have run out. Try again.", err)
	}
	var refused *api.APIError
	if errors.As(err, &refused) || errors.Is(err, api.ErrMachineInboxInvalid) {
		return remoteFailure(step, err)
	}
	return connectFailure(s.tunnel.NativeTransport(), machineID, step, "Try again in a minute.", err)
}

// machineInbox lists a machine's Inbox (the machine's newest 200) and filters it by name; truncated says the machine
// holds more than it listed, so a search may miss older files.
func (c *Core) machineInbox(a arguments) (any, error) {
	q := a.str("q")
	if len(q) > maxSearchBytes || strings.ContainsRune(q, 0) {
		return nil, failure("invalid_request", "Keep the search short.", nil)
	}
	return c.listMachineInbox(a.str("machineId"), "list", nil, strings.ToLower(q), "Paperboat could not read this machine's Inbox",
		func(ctx context.Context, h *http.Client, machineID string, credential api.MachineInboxCredential) ([]api.MachineInboxFile, int, bool, error) {
			files, total, err := api.MachineInbox(ctx, h, machineID, credential)
			return files, total, false, err
		})
}

// machineInboxFolder lists one level of the folder fileId, at any depth of a machine's Inbox.
func (c *Core) machineInboxFolder(a arguments) (any, error) {
	fileID := a.str("fileId")
	if !api.ValidMachineInboxFileID(fileID) {
		return nil, failure("invalid_request", "This folder cannot be opened. Refresh the machine's Inbox.", nil)
	}
	return c.listMachineInbox(a.str("machineId"), "read", []string{fileID}, "", "Paperboat could not open this folder", api.MachineInboxFolder)
}

type inboxLister func(context.Context, *http.Client, string, api.MachineInboxCredential) ([]api.MachineInboxFile, int, bool, error)

func (c *Core) listMachineInbox(machineID, operation string, fileIDs []string, q, step string, list inboxLister) (any, error) {
	if machineID == "" {
		return nil, failure("invalid_request", "Choose a machine.", nil)
	}
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	_, scope := s.selected() // the reply is refused if the session or the workspace changes meanwhile
	ctx, cancel := context.WithTimeout(c.lifetime, inboxListTimeout)
	defer cancel()
	stream, err := c.openMachineInbox(ctx, s, machineID, operation, fileIDs, step)
	if err != nil {
		return nil, err
	}
	defer stream.close()
	type listed struct {
		files   []api.MachineInboxFile
		total   int
		leftOut bool
	}
	answer, err := untilDone(ctx, func() (listed, error) {
		files, total, leftOut, err := list(ctx, stream.http, machineID, stream.credentials[0])
		return listed{files, total, leftOut}, err
	}, nil)
	if err != nil {
		return nil, nativeFailure(s, machineID, step, err)
	}
	if err := c.stillCurrent(s, scope); err != nil {
		return nil, err
	}
	items := make([]map[string]any, 0, len(answer.files))
	for _, f := range answer.files {
		if q == "" || strings.Contains(strings.ToLower(f.Name), q) {
			items = append(items, map[string]any{"id": f.ID, "name": f.Name, "size": f.Size, "receivedAt": f.ReceivedAt.UTC().Format(time.RFC3339), "folder": f.Folder, "items": f.Items})
		}
	}
	out := map[string]any{"items": items, "total": answer.total, "truncated": answer.total > len(answer.files)}
	if answer.leftOut {
		out["leftOut"] = true
	}
	return out, nil
}

// inboxName is the local name for a file named name on the server: its last path element only, in the portable form a
// browser saves a download under (console download names). A hidden file keeps its dot.
func inboxName(name string) string {
	name = strings.TrimSpace(strings.ToValidUTF8(name, "_"))
	name = strings.TrimLeft(name[strings.LastIndexAny(name, `/\`)+1:], " ")
	if name == "" || name == "." || name == ".." {
		return "file"
	}
	return transfername.Portable(name)
}

// machineInboxDownload streams one file of a machine's Inbox into this device's Inbox in the background; progress
// arrives as transfer events (incoming) and files.cancel and files.retry take its transferId. With folder, fileId is a
// folder, which the machine answers as a zip of it.
func (c *Core) machineInboxDownload(a arguments) (any, error) {
	machineID, fileID := a.str("machineId"), a.str("fileId")
	folder, _ := a["folder"].(bool)
	if machineID == "" || !api.ValidMachineInboxFileID(fileID) {
		return nil, failure("invalid_request", "This file cannot be downloaded. Refresh the machine's Inbox.", nil)
	}
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	name := inboxName(a.str("name"))
	if folder {
		name = transfername.Portable(name + ".zip") // Portable again: the suffix can pass the name's length limit
	}
	t := &transfer{id: "x_" + uuid.NewString(), machineID: machineID, fileID: fileID, name: name, incoming: true, sent: map[string]int64{}}
	c.mu.Lock()
	for _, other := range c.transfers {
		if other.incoming && other.machineID == machineID && other.fileID == fileID {
			c.mu.Unlock()
			return nil, failure("busy", "This file is already downloading, or waits for Retry in your transfers.", nil)
		}
	}
	if len(c.transfers) >= maxTransfers {
		c.mu.Unlock()
		return nil, failure("busy", "Too many transfers are open. Finish or cancel one first.", nil)
	}
	ctx, cancel, err := c.addTransfer(s, t)
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	go c.runClaimed(ctx, cancel, t)
	return map[string]any{"transferId": t.id}, nil
}

// runDownload is one download: a slot, the stream, the size and disk checks, a hidden temp file in the Inbox, then
// publish under a free name (inbox.Publish, as the laptop Inbox does). A failed attempt keeps the temp file and the
// next one (Retry) asks the machine for the rest (Range with If-Range, as the laptop Inbox does, inbox.go:469); the
// file goes when the download is published, cancelled or dropped (transfer.closeFiles).
func (c *Core) runDownload(ctx context.Context, t *transfer) error {
	offset, etag := t.resumePoint()
	t.mu.Lock()
	t.sent = map[string]int64{t.fileID: offset}
	t.mu.Unlock()
	c.transferEvent(t, "preparing", offset, "")
	s, err := c.currentSession()
	if err != nil {
		return err
	}
	select {
	case c.downloads <- struct{}{}:
	default:
		c.transferEvent(t, "waiting", 0, "Waiting for another download to finish.")
		select {
		case c.downloads <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	defer func() { <-c.downloads }()
	stream, stop := context.WithCancel(ctx)
	defer stop()
	idle := time.AfterFunc(downloadIdle, stop)
	defer idle.Stop()
	step := "Paperboat could not download " + t.name
	stalled := func(err error) error {
		if ctx.Err() == nil && stream.Err() != nil {
			return failure("network", "The download of "+t.name+" stalled. Tap Retry.", err)
		}
		return err
	}
	machine, err := c.openMachineInbox(stream, s, t.machineID, "read", []string{t.fileID}, step)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return stalled(err)
	}
	defer machine.close()
	opened, err := untilDone(stream, func() (api.MachineInboxDownload, error) {
		return api.MachineInboxContent(stream, machine.http, t.machineID, machine.credentials[0], offset, etag)
	}, func(late api.MachineInboxDownload) { late.Body.Close() })
	body, size := opened.Body, opened.Size
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return stalled(nativeFailure(s, t.machineID, step, err))
	}
	defer body.Close()
	offset = opened.Offset // 0 when the machine sent the whole file again: the kept bytes are not this file's
	t.mu.Lock()
	t.size, t.etag = size, opened.ETag
	t.sent[t.fileID] = offset
	t.mu.Unlock()
	dir := c.inboxDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return failure("inbox", "Paperboat could not prepare this phone's Inbox. Restart the app.", err)
	}
	remaining := size - offset
	c.mu.Lock()
	others := c.downloading
	c.downloading += remaining
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.downloading -= remaining
		c.mu.Unlock()
	}()
	if free, err := availableSpace(dir); err != nil || free < uint64(others+remaining)+freeReserve {
		return failure("refused", "This phone has no room for "+t.name+". Free some space, then tap Retry.", err)
	}
	temp, err := t.openStage(dir, offset)
	if err != nil {
		return failure("inbox", "Paperboat could not write to this phone's Inbox. Restart the app.", err)
	}
	c.transferEvent(t, "sending", offset, "")
	reader := &progressBody{ReadCloser: &idleBody{ReadCloser: body, timer: idle}, report: func(n int64) { c.transferProgress(t, n) }, sent: offset}
	written, copyErr := io.Copy(temp, io.LimitReader(reader, remaining+1))
	closeErr := errors.Join(temp.Sync(), temp.Close())
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case copyErr != nil:
		return stalled(failure("network", "The download of "+t.name+" stopped. Tap Retry.", copyErr))
	case written > remaining:
		t.dropStage() // more than the machine declared: nothing of it is trusted
		return failure("server", fmt.Sprintf("The machine sent more than the %d bytes it declared of %s. Tap Retry.", size, t.name), nil)
	case written != remaining:
		return failure("server", fmt.Sprintf("The machine sent %d bytes of %s instead of %d. Tap Retry.", offset+written, t.name, size), nil)
	case closeErr != nil:
		return failure("inbox", "Paperboat could not save "+t.name+" on this phone. Free some space, then tap Retry.", closeErr)
	}
	defer t.dropStage() // published or not, a complete file is not resumed
	saved, err := inbox.Publish(dir, temp.Name(), t.name)
	if err != nil {
		return failure("inbox", "Paperboat could not save "+t.name+" on this phone. Tap Retry.", err)
	}
	t.mu.Lock()
	t.saved = filepath.Base(saved)
	t.mu.Unlock()
	c.emit("inbox", map[string]any{})
	return nil
}

// resumePoint is how many bytes of the file an earlier attempt kept, and the version of the file they belong to.
func (t *transfer) resumePoint() (int64, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stage == "" || t.etag == "" { // a machine that named no version cannot resume: the whole file again
		return 0, ""
	}
	info, err := os.Stat(t.stage)
	if err != nil {
		t.stage, t.etag = "", ""
		return 0, ""
	}
	if info.Size() >= t.size { // every byte is there but the save failed: a Range from the end would be refused (416)
		return 0, ""
	}
	return info.Size(), t.etag
}

// openStage opens the download's temp file for writing at offset: the kept one when offset bytes of it are resumed,
// else an empty one (an owned name: RemoveStaleStaging sweeps it if the app is killed).
func (t *transfer) openStage(dir string, offset int64) (*os.File, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stage != "" {
		flags := os.O_WRONLY | os.O_APPEND
		if offset == 0 {
			flags = os.O_WRONLY | os.O_TRUNC
		}
		f, err := os.OpenFile(t.stage, flags, 0o600)
		if err == nil {
			return f, nil
		}
		if offset > 0 {
			return nil, err // the bytes to continue are gone: never write the rest into an empty file
		}
	}
	f, err := inbox.StageFile(dir)
	if err != nil {
		return nil, err
	}
	t.stage = f.Name()
	return f, nil
}

// dropStage deletes the download's temp file.
func (t *transfer) dropStage() {
	t.mu.Lock()
	stage := t.stage
	t.stage, t.etag = "", ""
	t.mu.Unlock()
	if stage != "" {
		_ = os.Remove(stage)
	}
}

// idleBody pushes the stall deadline back each time downloadMinProgress more bytes arrive, so a trickle that keeps
// the connection open cannot hold a download slot for hours.
type idleBody struct {
	io.ReadCloser
	timer *time.Timer
	since int64 // bytes since the deadline last moved
}

func (b *idleBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if b.since += int64(n); b.since >= downloadMinProgress {
		b.since = 0
		b.timer.Reset(downloadIdle)
	}
	return n, err
}

// transferProgress reports a download's bytes at the progressBody's pace.
func (c *Core) transferProgress(t *transfer, n int64) {
	t.mu.Lock()
	t.sent[t.fileID] = n
	t.mu.Unlock()
	c.transferEvent(t, "sending", n, "")
}

// inboxFileIDs is the argument fileIds without repeats; false when it is not 1 to most Inbox file ids.
func (a arguments) inboxFileIDs(most int) ([]string, bool) {
	raw, _ := a["fileIds"].([]any)
	if len(raw) == 0 || len(raw) > most {
		return nil, false
	}
	ids := make([]string, 0, len(raw))
	for _, v := range raw {
		id, _ := v.(string)
		if !api.ValidMachineInboxFileID(id) {
			return nil, false
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, true
}

// machineInboxDelete deletes up to 200 files over one native stream, each with its own single-use credential. A file
// already gone or refused is a failed row; the call fails only when nothing was deleted. Once the machine itself fails
// (unreachable, signed out), the remaining files get that failure without more calls.
func (c *Core) machineInboxDelete(a arguments) (any, error) {
	machineID := a.str("machineId")
	ids, ok := a.inboxFileIDs(maxInboxDeletes)
	if machineID == "" || !ok {
		return nil, failure("invalid_request", fmt.Sprintf("Choose a machine and 1 to %d files of its Inbox.", maxInboxDeletes), nil)
	}
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	deleted, failed := []string{}, []map[string]any{}
	var first, machineWide *userError
	fail := func(id string, u *userError) {
		if first == nil {
			first = u
		}
		failed = append(failed, map[string]any{"id": id, "code": u.code, "message": u.text()})
	}
	// Credentials are signed per chunk, just before use, so a slow delete never outlives them.
	for chunk := range slices.Chunk(ids, api.MaxMachineInboxBatch) {
		if machineWide == nil {
			machineWide = c.deleteChunk(s, machineID, chunk, func(id string) { deleted = append(deleted, id) }, fail)
			continue
		}
		for _, id := range chunk {
			fail(id, machineWide)
		}
	}
	if len(deleted) == 0 {
		return nil, first
	}
	return map[string]any{"deleted": deleted, "failed": failed}, nil
}

// deleteChunk deletes up to api.MaxMachineInboxBatch files over one native stream and returns the machine-wide
// failure that stopped it (the rest of the chunk fails with it), or nil. A file already gone, refused, or whose
// credential the machine did not accept fails alone.
func (c *Core) deleteChunk(s *session, machineID string, ids []string, done func(string), fail func(string, *userError)) *userError {
	const step = "Paperboat could not delete this file"
	openCtx, cancel := context.WithTimeout(c.lifetime, 30*time.Second)
	defer cancel()
	var machineWide *userError
	machine, err := c.openMachineInbox(openCtx, s, machineID, "delete", ids, step)
	if err == nil {
		defer machine.close()
	}
	for i, id := range ids {
		u := machineWide
		if u == nil {
			if err == nil {
				err = c.deleteOne(s, machine, machineID, machine.credentials[i], step)
				if err == nil {
					done(id)
					continue
				}
			}
			if !errors.As(err, &u) {
				u = &userError{code: "internal", message: "Paperboat could not delete this file. Try again.", cause: err}
			}
			if u.code != "not_found" && u.code != "refused" && u.code != "expired" {
				machineWide = u
			}
			if machine != nil {
				err = nil // the next file tries with its own credential
			}
		}
		fail(id, u)
	}
	return machineWide
}

func (c *Core) deleteOne(s *session, machine *machineInboxStream, machineID string, credential api.MachineInboxCredential, step string) error {
	ctx, cancel := context.WithTimeout(c.lifetime, deleteTimeout)
	defer cancel()
	if err := api.DeleteMachineInboxFile(ctx, machine.http, machineID, credential); err != nil {
		return nativeFailure(s, machineID, step, err)
	}
	return nil
}

// machineInboxSend has a machine send files and folders of its Inbox to another machine itself, as the console's Send to does. The
// first call starts them and answers sendId; asked again with it, it says how far those of fileIds are. A send the machine
// did not answer for is "unknown": asking again tells whether it ever started. holderId is the machine that keeps the
// files while the destination is offline (files.keepers); every ask names it, since the machine compares it. destinationId
// may be a phone of the account (the app's phone: true): the machine's pb send finds that out itself.
func (c *Core) machineInboxSend(a arguments) (any, error) {
	machineID, destination, sendID := a.str("machineId"), a.str("destinationId"), a.str("sendId")
	ids, ok := a.inboxFileIDs(connectorprotocol.MaxSharedFiles)
	if machineID == "" || destination == "" || destination == machineID || !ok {
		return nil, failure("invalid_request", fmt.Sprintf("Choose another machine and 1 to %d files.", connectorprotocol.MaxSharedFiles), nil)
	}
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	poll := sendID != ""
	if !poll {
		sendID = uuid.NewString()
	}
	ask := machinechannel.Request{SendID: sendID, MachineID: destination, HolderID: a.str("holderId"), Poll: poll}
	rows, err := c.askInboxSends(c.lifetime, s, machineID, ids, ask, "Paperboat could not send this file")
	if err != nil {
		return nil, err
	}
	sends := make([]map[string]any, len(rows))
	for i, row := range rows {
		sends[i] = map[string]any{"id": row.id, "state": "unknown"}
		if row.State != "" {
			sends[i]["state"], sends[i]["sent"], sends[i]["size"], sends[i]["error"] = row.State, row.Sent, row.Size, row.Error
		}
	}
	return map[string]any{"sendId": sendID, "sends": sends}, nil
}

// inboxSendRow is how far the send of one Inbox file is; State is "" when the machine did not answer for it.
type inboxSendRow struct {
	id string
	machinechannel.InboxSend
}

// askInboxSends starts the send ask names for each of ids, or with Poll asks how far they are. It fails only when the machine
// could not be reached for the first of them.
func (c *Core) askInboxSends(parent context.Context, s *session, machineID string, ids []string, ask machinechannel.Request, step string) ([]inboxSendRow, error) {
	rows := make([]inboxSendRow, 0, len(ids))
	sendID := ask.SendID
	for chunk := range slices.Chunk(ids, api.MaxMachineInboxBatch) {
		ctx, cancel := context.WithTimeout(parent, 30*time.Second)
		machine, err := c.openMachineInbox(ctx, s, machineID, "send", chunk, step)
		if err != nil && len(rows) == 0 {
			cancel()
			return nil, err
		}
		for i, id := range chunk {
			row := inboxSendRow{id: id}
			if err == nil {
				ask.SendID = sendID + "-" + id
				state, err := api.SendMachineInboxFile(ctx, machine.http, machineID, machine.credentials[i], ask)
				var refused *api.APIError
				switch {
				case err == nil:
					row.InboxSend = state
				case errors.As(err, &refused):
					row.State, row.Error = machinechannel.InboxSendFailed, refused.Code
				}
			}
			rows = append(rows, row)
		}
		if err == nil {
			machine.close()
		}
		cancel()
	}
	return rows, nil
}

// teamInboxRequests is every pending request addressed to the user (the console's "Waiting for you"), up to
// maxTeamInboxRows.
func (c *Core) teamInboxRequests(arguments) (any, error) {
	client, ctx, cancel, done, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	requests, _, err := client.TeamInboxRequestsPage(ctx, map[string][]string{"state": {"pending"}, "owner": {"mine"}}, maxTeamInboxRows)
	if err != nil {
		return nil, remoteFailure("Paperboat could not list the files waiting for you", err)
	}
	if err := done(); err != nil {
		return nil, err
	}
	rows := make([]map[string]any, 0, len(requests))
	for _, r := range requests {
		if err := validRequest(r); err != nil {
			return nil, err
		}
		rows = append(rows, requestRow(r))
	}
	return map[string]any{"requests": rows}, nil
}

func validRequest(r api.TeamInboxRequest) error {
	if r.RequestID == "" || len(r.RequestID) > 256 || r.FileCount < 0 || r.TotalBytes < 0 || r.CommittedBytes < 0 || r.ExpiresAt.IsZero() {
		return failure("server", "Paperboat could not list the files waiting for you. The server's answer was not valid; update the app if it repeats.", nil)
	}
	return nil
}

func requestRow(r api.TeamInboxRequest) map[string]any {
	return map[string]any{"requestId": r.RequestID, "sourceMachineId": r.SourceMachineID, "sourceMachineName": machineLabel(r.SourceMachineName),
		"destinationMachineId": r.DestinationMachineID, "destinationMachineName": machineLabel(r.DestinationMachineName), "files": []any{}, // teamInbox.files fills them in
		"fileCount": r.FileCount, "totalBytes": r.TotalBytes, "stored": r.Stored, "expiresAt": r.ExpiresAt.UTC().Format(time.RFC3339), "decisionGeneration": r.DecisionGeneration}
}

// teamInboxFiles is the file names of listed requests, opened by the user's own machines and read over the app's encrypted
// stream; Paperboat's servers only sign the question. The lists show their rows first and ask this for the rest.
func (c *Core) teamInboxFiles(a arguments) (any, error) {
	ids, err := idList(a)
	if err != nil {
		return nil, err
	}
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	client, ctx, cancel, done, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	grants, err := client.FileListGrants(ctx, ids)
	if err != nil {
		return nil, apiFailure("Paperboat could not ask your machines for the file names", err)
	}
	lists := tunnel.ReadFileLists(ctx, s.tunnel, grants)
	if err := done(); err != nil {
		return nil, err
	}
	out := make(map[string]any, len(lists))
	for id, files := range lists {
		rows := make([]map[string]any, 0, len(files))
		for _, f := range files {
			rows = append(rows, map[string]any{"name": f.Basename, "size": f.Size})
		}
		out[id] = rows
	}
	return map[string]any{"files": out}, nil
}

func machineLabel(name string) string {
	if name = strings.TrimSpace(name); name == "" {
		return removedMachineLabel
	}
	return name
}

// teamInboxDecide approves or declines one request.
func (c *Core) teamInboxDecide(a arguments) (any, error) {
	requestID, decision, generation := a.str("requestId"), a.str("decision"), a.integer("expectedGeneration")
	if requestID == "" || decision != "approve" && decision != "decline" || generation < 0 {
		return nil, failure("invalid_request", "This answer cannot be sent. Update the app.", nil)
	}
	client, ctx, cancel, _, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	step := "Paperboat could not " + decision + " these files"
	updated, err := client.DecideTeamInboxRequest(ctx, requestID, decision, uint64(generation))
	if err != nil {
		return nil, remoteFailure(step, err)
	}
	if err := validRequest(updated); err != nil {
		return nil, err
	}
	return requestRow(updated), nil
}

// teamInboxTransfers is the console's Transfers list (console/components/files/transfers.tsx:22-29): approved
// requests the user sends or receives that are sending, paused, or failed and not yet expired, and files that a machine or
// storage keeps until their computer is back ("paused", for the reason "waiting_...").
func (c *Core) teamInboxTransfers(arguments) (any, error) {
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	me := s.profile.Account.ID
	client, ctx, cancel, done, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	var requests []api.TeamInboxRequest
	for _, state := range []string{"approved", "pending", "consumed"} {
		page, _, err := client.TeamInboxRequestsPage(ctx, map[string][]string{"state": {state}}, maxTeamInboxRows)
		if err != nil {
			return nil, remoteFailure("Paperboat could not list your transfers", err)
		}
		requests = append(requests, page...)
	}
	if err := done(); err != nil {
		return nil, err
	}
	now := serverclock.Now()
	rows := []map[string]any{}
	for _, r := range requests {
		waiting := r.Stored && r.ExpiresAt.After(now) && (r.Status != "pending" || r.SenderAccount == me)
		live := r.Status == "approved" && (r.TransferState == "sending" || r.TransferState == "paused" || r.TransferState == "failed" && r.ExpiresAt.After(now))
		if !live && !waiting || me == "" || r.SenderAccount != me && r.RecipientAccount != me {
			continue
		}
		if err := validRequest(r); err != nil {
			return nil, err
		}
		row := requestRow(r)
		out := map[string]any{"requestId": r.RequestID, "fileCount": row["fileCount"], "sourceMachineName": row["sourceMachineName"],
			"destinationMachineName": row["destinationMachineName"], "committedBytes": r.CommittedBytes, "totalBytes": row["totalBytes"],
			"state": r.TransferState, "outgoing": r.SenderAccount == me}
		if r.PauseReason != "" {
			out["pauseReason"] = r.PauseReason
		}
		if waiting {
			reason := r.Waiting
			if reason == "" && r.Status == "pending" {
				reason = "approval"
			} else if reason == "" {
				reason = "storage"
			}
			out["state"], out["pauseReason"], out["holderName"] = "paused", "waiting_"+reason, r.HeldMachineName
		}
		rows = append(rows, out)
	}
	return map[string]any{"transfers": rows}, nil
}

// filesTransferMode and filesSetTransferMode read and change the account's transfer mode (console Files settings).
func (c *Core) filesTransferMode(arguments) (any, error) {
	client, ctx, cancel, _, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	mode, err := client.FileTransferMode(ctx)
	if err != nil {
		return nil, remoteFailure("Paperboat could not read your transfer mode", err)
	}
	return map[string]any{"mode": mode}, nil
}

func (c *Core) filesSetTransferMode(a arguments) (any, error) {
	mode := a.str("mode")
	if mode != "automatic" && mode != "unlimited" {
		return nil, failure("invalid_request", "That transfer mode is not allowed. Update the app.", nil)
	}
	client, ctx, cancel, _, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	if err := client.SetFileTransferMode(ctx, mode); err != nil {
		return nil, remoteFailure("Paperboat could not change your transfer mode", err)
	}
	return map[string]any{"mode": mode}, nil
}

// shareFailure is remoteFailure for the share route, whose own refusals read differently: its size cap is the
// server's shared-file limit in the server's words, not the 2 GiB download cap, and an app signed in before inbox:share
// existed has to sign in again to get it.
func shareFailure(step string, err error) error {
	var refused *api.APIError
	if errors.As(err, &refused) {
		switch refused.Code {
		case "file_too_large":
			return failure("file_too_large", refused.ServerMessage, err)
		case "insufficient_scope":
			return failure("forbidden", step+": sign out and sign in again on this phone to share files.", err)
		}
	}
	return remoteFailure(step, err)
}

// machineInboxShare makes one share link for files and folders of a machine's Inbox, as the console's Share dialog does
// (console/lib/files.ts share, new-tunnel.tsx Starting): a file temporary tunnel until now+lifetime, then a bounded wait for
// the edge to route it.
func (c *Core) machineInboxShare(a arguments) (any, error) {
	machineID, access, hours := a.str("machineId"), a.str("accessMode"), a.integer("lifetimeHours")
	fileIDs, ok := a.inboxFileIDs(connectorprotocol.MaxSharedFiles)
	if machineID == "" || !ok || access != "public" && access != "private" || hours != 1 && hours != 8 && hours != 24 {
		return nil, failure("invalid_request", "This share link cannot be made. Update the app.", nil)
	}
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	client, err := c.client(s)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.lifetime, time.Minute)
	defer cancel()
	step := "Paperboat could not make a share link"
	// Without an answer the server's own check decides.
	if configuration, err := client.ClientConfiguration(ctx); err == nil && a.integer("bytes") > configuration.SharedFileMaxBytes {
		return nil, failure("file_too_large", connectorprotocol.SharedTooLarge(configuration.SharedFileMaxBytes), nil)
	}
	expires := serverclock.Now().Add(time.Duration(hours) * time.Hour).UTC()
	id, err := client.ShareMachineInboxFiles(ctx, machineID, fileIDs, access, expires)
	if err != nil {
		return nil, shareFailure(step, err)
	}
	lease, err := client.WaitInboxShare(ctx, id)
	link := publicURL(lease.Endpoint)
	switch {
	case errors.Is(err, api.ErrInboxShareEnded):
		return nil, failure("machine_offline", step+": the machine went offline before the link was ready. Try again when it is back.", nil)
	case errors.Is(err, api.ErrInboxShareNotReady), err == nil && link == "":
		return nil, failure("busy", step+": the link is not ready yet. Try again in a minute.", ctx.Err())
	case err != nil:
		return nil, remoteFailure(step, err)
	}
	if lease.UserDeadline != nil {
		expires = lease.UserDeadline.UTC()
	}
	return map[string]any{"url": link, "expiresAt": expires.Format(time.RFC3339), "accessMode": lease.AccessMode}, nil
}
