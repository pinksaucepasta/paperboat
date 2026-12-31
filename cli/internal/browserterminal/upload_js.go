//go:build js && wasm

package browserterminal

import (
	"encoding/json"
	"sync"
	"syscall/js"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

// fileUpload streams one file to the machine: it reads the file, holds itself to the pace and the machine's window, and
// takes the machine's reports.
type fileUpload struct {
	id     string
	size   int64
	window int64 // bytes the machine takes before it wrote them

	mu                      sync.Mutex
	pace                    *uploadPace
	sent, received, written int64
	failure                 string // why it ended early: a code of the machine's or of this side's
	changed                 chan struct{}
	ended                   chan struct{}
	endOnce                 sync.Once
}

func (u *fileUpload) end(failure string) {
	u.endOnce.Do(func() {
		u.mu.Lock()
		u.failure = failure
		u.mu.Unlock()
		close(u.ended)
	})
}

// claim takes n bytes for sending from offset, or reports that they must wait for the machine.
func (u *fileUpload) claim(offset, n int64) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if offset+n-u.received > u.pace.window {
		u.pace.full = true
		return false
	}
	if offset+n-u.written > u.window {
		return false
	}
	u.sent = offset + n
	u.pace.sending(u.sent, time.Now())
	return true
}

// apiUploadFile(connectionID, {transfer_id, offset}, file) starts streaming the file from offset and, called again,
// resolves with the next progress: {result: {offset, done}}. It always resolves within seconds; an ended upload
// resolves done, or its error.
func apiUploadFile(_ js.Value, args []js.Value) any {
	if len(args) != 3 || args[1].Type() != js.TypeObject || args[2].Type() != js.TypeObject || args[2].Get("size").Type() != js.TypeNumber {
		return errorObject("invalid_request", "The file request is invalid.")
	}
	id, from := stringProperty(args[1], "transfer_id"), args[1].Get("offset")
	size := int64(args[2].Get("size").Float())
	if id == "" || from.Type() != js.TypeNumber || size < 1 || size > browserFileLimit {
		return errorObject("invalid_request", "The file request is invalid.")
	}
	offset, file := int64(from.Float()), args[2]
	connection := getConnection(args[0].String())
	if connection == nil {
		return errorObject("connection_closed", "Reconnect to resume the file upload.")
	}
	if connection.config.Role != "owner" {
		return errorObject("not_found_or_forbidden", "Only the terminal owner can upload files.")
	}
	connection.mu.Lock()
	upload := connection.upload
	running := upload != nil
	if running {
		select {
		case <-upload.ended:
			running = upload.id == id // its end is still to be told
		default:
			if upload.id != id {
				connection.mu.Unlock()
				return errorObject("file_busy", "Wait for the current file upload.")
			}
		}
	}
	if !running {
		if offset < 0 || offset >= size {
			connection.mu.Unlock()
			return errorObject("invalid_request", "The file request is invalid.")
		}
		connection.uploadPace.begin(offset)
		upload = &fileUpload{id: id, size: size, pace: &connection.uploadPace, sent: offset, received: offset, written: offset, changed: make(chan struct{}, 1), ended: make(chan struct{})}
		connection.upload = upload
	}
	connection.mu.Unlock()
	return browserPromise(func() any {
		if running {
			return connection.uploadProgress(upload, offset)
		}
		return connection.startUpload(upload, offset, file)
	})
}

func (connection *browserTerminal) forgetUpload(upload *fileUpload) {
	connection.mu.Lock()
	if connection.upload == upload {
		connection.upload = nil
	}
	connection.mu.Unlock()
}

func (connection *browserTerminal) startUpload(upload *fileUpload, offset int64, file js.Value) any {
	payload, _ := json.Marshal(map[string]any{"action": "stream", "transfer_id": upload.id, "offset": offset})
	response, failed := connection.fileCall(payload)
	var answer struct {
		Result struct {
			StreamID uint32 `json:"stream_id"`
			Window   int64  `json:"window"`
		} `json:"result"`
	}
	if failed == nil && (json.Unmarshal(response.Payload, &answer) != nil || answer.Result.StreamID == 0 || answer.Result.Window < uploadFrameBytes) {
		failed = errorObject("invalid_response", "The machine returned an invalid file response.")
	}
	if failed != nil {
		upload.end("file_failed")
		connection.forgetUpload(upload)
		return failed
	}
	upload.window = answer.Result.Window
	go connection.sendFile(upload, answer.Result.StreamID, offset, file)
	return uploadAnswer(offset, false)
}

func uploadAnswer(offset int64, done bool) any {
	return js.ValueOf(map[string]any{"result": map[string]any{"offset": float64(offset), "done": done}})
}

// sendFile reads the file and sends it as the stream's input frames, each named by its offset + 1.
func (connection *browserTerminal) sendFile(upload *fileUpload, streamID uint32, offset int64, file js.Value) {
	defer func() {
		if recover() != nil {
			upload.end("file_failed")
		}
	}()
	for offset < upload.size {
		buffer, err := awaitBlob(file.Call("slice", float64(offset), float64(min(offset+uploadReadBytes, upload.size))).Call("arrayBuffer"))
		var data []byte
		if err == nil {
			data, err = bytesFromJS(js.Global().Get("Uint8Array").New(buffer))
		}
		if err != nil || int64(len(data)) != min(uploadReadBytes, upload.size-offset) {
			upload.end("file_read_failed")
			return
		}
		for len(data) > 0 {
			part := data[:min(len(data), uploadFrameBytes)]
			for !upload.claim(offset, int64(len(part))) {
				select {
				case <-upload.changed:
				case <-upload.ended:
					return
				case <-connection.fileDone:
					return
				}
			}
			encoded, err := protocol.EncodeTerminalInput(protocol.TerminalInputFrame{StreamID: streamID, Sequence: uint64(offset) + 1, Data: part}, nil)
			if err != nil {
				upload.end("file_failed")
				return
			}
			select {
			case connection.uploadWrites <- terminalWrite{kind: appKindBinary, payloads: [][]byte{encoded}, file: true}:
			case <-upload.ended:
				return
			case <-connection.fileDone:
				return
			}
			offset += int64(len(part))
			data = data[len(part):]
		}
	}
}

// uploadProgress waits until more than offset is written or the upload ended, a few seconds at most.
func (connection *browserTerminal) uploadProgress(upload *fileUpload, offset int64) any {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	until := time.Now().Add(5 * time.Second)
	for {
		select {
		case <-connection.fileDone:
			return errorObject("connection_closed", "Reconnect to resume the file upload.")
		case <-upload.ended:
			connection.forgetUpload(upload)
			if upload.failure != "" {
				code, message := browserFileFailure(upload.failure)
				return errorObject(code, message)
			}
			return uploadAnswer(upload.size, true)
		case <-tick.C:
			upload.mu.Lock()
			written := upload.written
			upload.mu.Unlock()
			if written > offset || !time.Now().Before(until) {
				return uploadAnswer(written, false)
			}
		}
	}
}

// deliverUploadEvent takes the machine's reports of the upload in progress, in the read loop.
func (connection *browserTerminal) deliverUploadEvent(frame protocol.Frame) bool {
	if frame.Capability != "file-transfer.v1" {
		return false
	}
	var event struct {
		Event      string `json:"event"`
		TransferID string `json:"transfer_id"`
		Received   int64  `json:"received"`
		Written    int64  `json:"written"`
		Error      string `json:"error"`
	}
	connection.mu.Lock()
	upload := connection.upload
	connection.mu.Unlock()
	if json.Unmarshal(frame.Payload, &event) != nil || upload == nil || event.TransferID != upload.id {
		return true // the end of an upload the page gave up
	}
	upload.mu.Lock()
	valid := event.Received >= upload.received && event.Received <= upload.sent && event.Written >= upload.written && event.Written <= event.Received
	if valid {
		upload.received, upload.written = event.Received, event.Written
		upload.pace.received(upload.received, upload.sent, time.Now())
	}
	upload.mu.Unlock()
	select {
	case upload.changed <- struct{}{}:
	default:
	}
	if event.Event == "file_upload_end" {
		if event.Error == "" && (!valid || event.Written != upload.size) {
			event.Error = "file_failed"
		}
		upload.end(event.Error)
	}
	return true
}
