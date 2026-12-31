//go:build js && wasm

package main

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"syscall/js"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/browserbroadcast"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

const (
	websocketQueueDepth = 32
	// recordingQueueDepth holds one replay segment (recording.MaxSegmentFile) in TLS records of up to
	// 16 KiB, sent with no output window: a recording-mode connection reads one segment per request. It also holds
	// callMaxInFlight Inbox ranges of a machine-mode connection.
	recordingQueueDepth = 1280
	websocketWriteLimit = 1 << 20
	websocketWriteWait  = 10 * time.Second
	terminalInputLimit  = protocol.MaxBinaryFrame - 13
)

var browserRuntime = struct {
	sync.Mutex
	identities  map[string]*browserIdentity
	connections map[string]*browserTerminal
}{identities: make(map[string]*browserIdentity), connections: make(map[string]*browserTerminal)}

type terminalConfig struct {
	Mode              string
	URL               string
	Subprotocols      []string
	OwnerAccountID    string
	MachineID         string
	RootKeyID         string
	RootPublicKey     string
	RootFingerprint   string
	TerminalSessionID string
	TerminalName      string // what the person calls it, for a recording made of it
	Role              string
	FromSequence      uint64
	AtLiveBoundary    bool
}

type browserTerminal struct {
	id       string
	identity *browserIdentity
	callback js.Value
	config   terminalConfig

	mu              sync.Mutex
	websocket       *browserWSConn
	tls             *tls.Conn
	streamID        uint32
	attachmentID    string
	attachmentLease uint64
	inputSequence   uint64
	resizeSequence  uint64
	cursorRequestID string
	fileRequests    map[string]chan protocol.Frame
	calls           map[string]pendingCall
	inspectorReady  bool
	recordingReady  bool
	machineReady    bool
	machineRanges   map[uint32]*machineRange // machine mode: the Inbox ranges in flight, by stream
	replay          *replayRange             // recording mode: the paced replay in progress
	upload          *fileUpload              // the file streaming to the machine
	uploadPace      uploadPace
	uploadWrites    chan terminalWrite // its frames, written when nothing else waits
	fileDone        chan struct{}
	fileCloseOnce   sync.Once
	filesAvailable  bool
	attached        bool
	stopping        atomic.Bool
	ended           atomic.Bool
	heard           atomic.Int64 // unix nanos of the last frame from the machine (watchSilence)
	stalled         atomic.Bool
	emitFailed      atomic.Bool // an event callback threw; reported once per connection (emit)
	stopOnce        sync.Once
	keyEvents       chan browserbroadcast.Epoch
	writes          *terminalWriterQueue
	// attachState is the attachment the page was told about; a resync re-sends it with a fresh screen.
	attachState terminalAttachState
	// screenRequestID is the pending request for a fresh screen; resynced hands its boundary to readBroadcast.
	screenRequestID string
	resynced        chan uint64
}

type websocketMessage struct {
	data   []byte
	binary bool
}

type browserWSConn struct {
	socket js.Value

	messages   chan websocketMessage
	broadcasts *terminalReceiveQueue
	opened     chan struct{}
	done       chan struct{}
	failure    chan error

	mu            sync.Mutex
	readDeadline  time.Time
	writeDeadline time.Time
	readBuffer    []byte
	readOffset    int
	closeErr      error
	openOnce      sync.Once
	doneOnce      sync.Once
	writeMu       sync.Mutex
	fileRecords   atomic.Bool // set by the write loop while it writes a file-transfer request: its records carry the file envelope
	closeOnce     sync.Once
	handlers      []js.Func
}

func main() {
	api := js.Global().Get("Object").New()
	api.Set("createIdentity", js.FuncOf(apiCreateIdentity))
	api.Set("inspectRoot", js.FuncOf(apiInspectRoot))
	api.Set("discardIdentity", js.FuncOf(apiDiscardIdentity))
	api.Set("connect", js.FuncOf(apiConnect))
	api.Set("sendInput", js.FuncOf(apiSendInput))
	api.Set("resize", js.FuncOf(apiResize))
	api.Set("activity", js.FuncOf(apiActivity))
	api.Set("visible", js.FuncOf(apiVisible))
	api.Set("resync", js.FuncOf(apiResync))
	api.Set("ack", js.FuncOf(apiAck))
	api.Set("cursor", js.FuncOf(apiCursor))
	api.Set("probe", js.FuncOf(apiProbe))
	api.Set("hashFile", js.FuncOf(apiHashFile))
	api.Set("packFolder", js.FuncOf(apiPackFolder))
	api.Set("fileRequest", js.FuncOf(apiFileRequest))
	api.Set("uploadFile", js.FuncOf(apiUploadFile))
	api.Set("inspectorRequest", js.FuncOf(apiInspectorRequest))
	api.Set("recordingControl", js.FuncOf(apiRecordingControl))
	api.Set("recordingRead", js.FuncOf(apiRecordingRead))
	api.Set("history", js.FuncOf(apiHistory))
	api.Set("machineRequest", js.FuncOf(apiMachineRequest))
	api.Set("machineRead", js.FuncOf(apiMachineRead))
	api.Set("leave", js.FuncOf(apiLeave))
	js.Global().Set("paperboatBrowserTerminal", api)
	select {}
}

func getConnection(id string) *browserTerminal {
	browserRuntime.Lock()
	defer browserRuntime.Unlock()
	return browserRuntime.connections[id]
}

func stringProperty(value js.Value, name string) string {
	property := value.Get(name)
	if property.Type() != js.TypeString {
		return ""
	}
	return property.String()
}

func bytesFromJS(value js.Value) ([]byte, error) {
	if value.Type() == js.TypeString {
		return []byte(value.String()), nil
	}
	if value.Type() != js.TypeObject || value.IsNull() {
		return nil, errors.New("expected byte array or string")
	}
	array := js.Global().Get("Uint8Array").New(value)
	length := array.Get("byteLength").Int()
	if length < 0 || length > 1<<20 {
		return nil, errors.New("byte array is too large")
	}
	data := make([]byte, length)
	if js.CopyBytesToGo(data, array) != length {
		return nil, errors.New("byte array could not be copied")
	}
	return data, nil
}

func jsByteArray(data []byte) js.Value {
	array := js.Global().Get("Uint8Array").New(len(data))
	js.CopyBytesToJS(array, data)
	return array
}

func jsObject(values map[string]any) js.Value {
	result := js.Global().Get("Object").New()
	for name, value := range values {
		switch typed := value.(type) {
		case js.Value:
			result.Set(name, typed)
		case json.RawMessage:
			parsed := js.Global().Get("JSON").Call("parse", string(typed))
			result.Set(name, parsed)
		default:
			result.Set(name, js.ValueOf(typed))
		}
	}
	return result
}

func errorObject(code, message string) js.Value {
	return js.ValueOf(map[string]any{"error": code, "message": message})
}

var _ net.Conn = (*browserWSConn)(nil)
