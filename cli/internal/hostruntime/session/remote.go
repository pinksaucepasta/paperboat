package session

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/history"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordings"
	"sync"
)

// RemoteCall is the private, authenticated terminal-owner transport.
type RemoteCall func(context.Context, string, json.RawMessage) (json.RawMessage, error)
type RemoteManager struct {
	call RemoteCall
	mu   sync.Mutex
	last error
}

func NewRemoteManager(call RemoteCall) (*RemoteManager, error) {
	if call == nil {
		return nil, ErrInvalidSession
	}
	return &RemoteManager{call: call}, nil
}
func (m *RemoteManager) LastError() error { m.mu.Lock(); defer m.mu.Unlock(); return m.last }
func (m *RemoteManager) forward(ctx context.Context, op string, body json.RawMessage) (json.RawMessage, error) {
	result, err := m.call(ctx, op, body)
	m.mu.Lock()
	m.last = err
	m.mu.Unlock()
	return result, err
}
func (m *RemoteManager) invoke(ctx context.Context, op string, args, out any) error {
	encoded, err := json.Marshal(args)
	if err != nil {
		return err
	}
	body, err := m.forward(ctx, op, encoded)
	if err == nil {
		err = json.Unmarshal(body, out)
	}
	m.mu.Lock()
	m.last = err
	m.mu.Unlock()
	return err
}
func (m *RemoteManager) ResourceCounts() map[string]uint64 {
	var out struct{ V0 map[string]uint64 }
	err := m.invoke(context.Background(), "ResourceCounts", struct{}{}, &out)
	_ = err
	return out.V0
}
func (m *RemoteManager) Create(ctx context.Context, request CreateRequest) (Snapshot, error) {
	var out struct{ V0 Snapshot }
	err := m.invoke(ctx, "Create", struct {
		Request            CreateRequest
		ManagedEnvironment []string
		Record             *recordings.StartRequest
	}{request, LaunchEnvironment(ctx), recordings.RequestFrom(ctx)}, &out)
	return out.V0, err
}

func (m *RemoteManager) BeginUpdate(transactionID string) error { return nil }
func (m *RemoteManager) EndUpdate(transactionID string) error   { return nil }
func (m *RemoteManager) Attach(sessionID, attachmentID string, fromSequence uint64) (AttachResult, error) {
	var out struct{ V0 AttachResult }
	err := m.invoke(context.Background(), "Attach", struct {
		Sessionid    string
		Attachmentid string
		Fromsequence uint64
	}{sessionID, attachmentID, fromSequence}, &out)
	return out.V0, err
}
func (m *RemoteManager) AttachParticipant(sessionID string, participant Participant, fromSequence uint64) (AttachResult, error) {
	var out struct{ V0 AttachResult }
	err := m.invoke(context.Background(), "AttachParticipant", struct {
		Sessionid    string
		Participant  remoteParticipant
		Fromsequence uint64
	}{sessionID, remoteParticipant{Participant: participant, Browser: participant.Browser, Dimensions: participant.Dimensions, SourceMachineID: participant.SourceMachineID}, fromSequence}, &out)
	return out.V0, err
}
func (m *RemoteManager) AttachParticipantAtGeneration(sessionID string, participant Participant, fromSequence, expectedGeneration uint64) (AttachResult, error) {
	var out struct{ V0 AttachResult }
	err := m.invoke(context.Background(), "AttachParticipantAtGeneration", struct {
		Sessionid          string
		Participant        remoteParticipant
		Fromsequence       uint64
		Expectedgeneration uint64
	}{sessionID, remoteParticipant{Participant: participant, Browser: participant.Browser, Dimensions: participant.Dimensions, SourceMachineID: participant.SourceMachineID}, fromSequence, expectedGeneration}, &out)
	return out.V0, err
}
func (m *RemoteManager) AttachLive(sessionID, attachmentID string) (AttachResult, error) {
	var out struct{ V0 AttachResult }
	err := m.invoke(context.Background(), "AttachLive", struct {
		Sessionid    string
		Attachmentid string
	}{sessionID, attachmentID}, &out)
	return out.V0, err
}
func (m *RemoteManager) AttachLiveParticipant(sessionID string, participant Participant) (AttachResult, error) {
	var out struct{ V0 AttachResult }
	err := m.invoke(context.Background(), "AttachLiveParticipant", struct {
		Sessionid   string
		Participant remoteParticipant
	}{sessionID, remoteParticipant{Participant: participant, Browser: participant.Browser, Dimensions: participant.Dimensions, SourceMachineID: participant.SourceMachineID}}, &out)
	return out.V0, err
}
func (m *RemoteManager) AttachLiveParticipantAtGeneration(sessionID string, participant Participant, expectedGeneration uint64) (AttachResult, error) {
	var out struct{ V0 AttachResult }
	err := m.invoke(context.Background(), "AttachLiveParticipantAtGeneration", struct {
		Sessionid          string
		Participant        remoteParticipant
		Expectedgeneration uint64
	}{sessionID, remoteParticipant{Participant: participant, Browser: participant.Browser, Dimensions: participant.Dimensions, SourceMachineID: participant.SourceMachineID}, expectedGeneration}, &out)
	return out.V0, err
}
func (m *RemoteManager) BrowserScreenAttachment(sessionID, attachmentID, accountID, clientID string, expectedGeneration uint64) ([]byte, uint64, error) {
	var out struct {
		V0 []byte
		V1 uint64
	}
	err := m.invoke(context.Background(), "BrowserScreenAttachment", struct {
		Sessionid          string
		Attachmentid       string
		Accountid          string
		Clientid           string
		Expectedgeneration uint64
	}{sessionID, attachmentID, accountID, clientID, expectedGeneration}, &out)
	return out.V0, out.V1, err
}
func (m *RemoteManager) History(sessionID string, request HistoryRequest) (protocol.TerminalHistoryPage, error) {
	var out struct{ V0 protocol.TerminalHistoryPage }
	err := m.invoke(context.Background(), "History", struct {
		Sessionid string
		Request   HistoryRequest
	}{sessionID, request}, &out)
	return out.V0, err
}
func (m *RemoteManager) BrowserReplayAttachment(sessionID, attachmentID, accountID, clientID string, expectedGeneration, fromSequence uint64) ([]history.Event, uint64, error) {
	var out struct {
		V0 []history.Event
		V1 uint64
	}
	err := m.invoke(context.Background(), "BrowserReplayAttachment", struct {
		Sessionid          string
		Attachmentid       string
		Accountid          string
		Clientid           string
		Expectedgeneration uint64
		Fromsequence       uint64
	}{sessionID, attachmentID, accountID, clientID, expectedGeneration, fromSequence}, &out)
	return out.V0, out.V1, err
}
func (m *RemoteManager) Detach(sessionID, attachmentID string) error {
	var out struct{}
	err := m.invoke(context.Background(), "Detach", struct {
		Sessionid    string
		Attachmentid string
	}{sessionID, attachmentID}, &out)
	return err
}
func (m *RemoteManager) DetachParticipantAtGeneration(sessionID, attachmentID, accountID, clientID string, expectedGeneration, lease uint64) error {
	var out struct{}
	err := m.invoke(context.Background(), "DetachParticipantAtGeneration", struct {
		Sessionid          string
		Attachmentid       string
		Accountid          string
		Clientid           string
		Expectedgeneration uint64
		Lease              uint64
	}{sessionID, attachmentID, accountID, clientID, expectedGeneration, lease}, &out)
	return err
}
func (m *RemoteManager) AttachmentOwnedBy(sessionID, attachmentID, accountID, clientID string) bool {
	var out struct{ V0 bool }
	err := m.invoke(context.Background(), "AttachmentOwnedBy", struct {
		Sessionid    string
		Attachmentid string
		Accountid    string
		Clientid     string
	}{sessionID, attachmentID, accountID, clientID}, &out)
	_ = err
	return out.V0
}
func (m *RemoteManager) Next(sessionID, attachmentID string) (history.Event, bool, error) {
	var out struct {
		V0 history.Event
		V1 bool
	}
	err := m.invoke(context.Background(), "Next", struct {
		Sessionid    string
		Attachmentid string
	}{sessionID, attachmentID}, &out)
	return out.V0, out.V1, err
}
func (m *RemoteManager) WaitNext(ctx context.Context, sessionID, attachmentID string, from uint64) (history.Event, error) {
	var out struct{ V0 history.Event }
	err := m.invoke(ctx, "WaitNext", struct {
		Sessionid    string
		Attachmentid string
		From         uint64
	}{sessionID, attachmentID, from}, &out)
	return out.V0, err
}
func (m *RemoteManager) Acknowledge(sessionID, attachmentID string, nextSequence uint64) error {
	var out struct{}
	err := m.invoke(context.Background(), "Acknowledge", struct {
		Sessionid    string
		Attachmentid string
		Nextsequence uint64
	}{sessionID, attachmentID, nextSequence}, &out)
	return err
}
func (m *RemoteManager) AcknowledgeAtGeneration(sessionID, attachmentID string, nextSequence, expectedGeneration uint64) error {
	var out struct{}
	err := m.invoke(context.Background(), "AcknowledgeAtGeneration", struct {
		Sessionid          string
		Attachmentid       string
		Nextsequence       uint64
		Expectedgeneration uint64
	}{sessionID, attachmentID, nextSequence, expectedGeneration}, &out)
	return err
}
func (m *RemoteManager) AttachmentStatus(sessionID, attachmentID string) (AttachmentState, uint64, error) {
	var out struct {
		V0 AttachmentState
		V1 uint64
	}
	err := m.invoke(context.Background(), "AttachmentStatus", struct {
		Sessionid    string
		Attachmentid string
	}{sessionID, attachmentID}, &out)
	return out.V0, out.V1, err
}
func (m *RemoteManager) Write(sessionID string, key InputKey, data []byte) (InputDecision, error) {
	var out struct{ V0 InputDecision }
	err := m.invoke(context.Background(), "Write", struct {
		Sessionid string
		Key       InputKey
		Data      []byte
	}{sessionID, key, data}, &out)
	return out.V0, err
}
func (m *RemoteManager) Interrupt(sessionID string, key InputKey, data byte) bool {
	var out struct{ V0 bool }
	err := m.invoke(context.Background(), "Interrupt", struct {
		Sessionid string
		Key       InputKey
		Data      byte
	}{sessionID, key, data}, &out)
	return err == nil && out.V0
}
func (m *RemoteManager) InputSequence(sessionID, clientID, attachmentID string, generation uint64) (uint64, error) {
	var out struct{ V0 uint64 }
	err := m.invoke(context.Background(), "InputSequence", struct {
		Sessionid    string
		Clientid     string
		Attachmentid string
		Generation   uint64
	}{sessionID, clientID, attachmentID, generation}, &out)
	return out.V0, err
}
func (m *RemoteManager) WriteStream(sessionID, attachmentID string, generation uint64, data []byte) error {
	var out struct{}
	err := m.invoke(context.Background(), "WriteStream", struct {
		Sessionid    string
		Attachmentid string
		Generation   uint64
		Data         []byte
	}{sessionID, attachmentID, generation, data}, &out)
	return err
}
func (m *RemoteManager) QueryInput(sessionID string, key InputKey) (InputDecision, error) {
	var out struct{ V0 InputDecision }
	err := m.invoke(context.Background(), "QueryInput", struct {
		Sessionid string
		Key       InputKey
	}{sessionID, key}, &out)
	return out.V0, err
}
func (m *RemoteManager) Resize(sessionID, attachmentID string, dimensions pty.Dimensions) error {
	var out struct{}
	err := m.invoke(context.Background(), "Resize", struct {
		Sessionid    string
		Attachmentid string
		Dimensions   pty.Dimensions
	}{sessionID, attachmentID, dimensions}, &out)
	return err
}
func (m *RemoteManager) ResizeParticipantAtGeneration(sessionID, attachmentID, accountID, clientID string, expectedGeneration uint64, dimensions pty.Dimensions) error {
	var out struct{}
	err := m.invoke(context.Background(), "ResizeParticipantAtGeneration", struct {
		Sessionid          string
		Attachmentid       string
		Accountid          string
		Clientid           string
		Expectedgeneration uint64
		Dimensions         pty.Dimensions
	}{sessionID, attachmentID, accountID, clientID, expectedGeneration, dimensions}, &out)
	return err
}
func (m *RemoteManager) ActivateParticipantAtGeneration(sessionID, attachmentID, accountID, clientID string, expectedGeneration uint64) error {
	var out struct{}
	err := m.invoke(context.Background(), "ActivateParticipantAtGeneration", struct {
		Sessionid          string
		Attachmentid       string
		Accountid          string
		Clientid           string
		Expectedgeneration uint64
	}{sessionID, attachmentID, accountID, clientID, expectedGeneration}, &out)
	return err
}
func (m *RemoteManager) ShowParticipant(sessionID, attachmentID, accountID, clientID string, expectedGeneration uint64, visible bool) error {
	var out struct{}
	err := m.invoke(context.Background(), "ShowParticipant", struct {
		Sessionid          string
		Attachmentid       string
		Accountid          string
		Clientid           string
		Expectedgeneration uint64
		Visible            bool
	}{sessionID, attachmentID, accountID, clientID, expectedGeneration, visible}, &out)
	return err
}
func (m *RemoteManager) Signal(sessionID string, generation uint64, signal pty.Signal) error {
	var out struct{}
	err := m.invoke(context.Background(), "Signal", struct {
		Sessionid  string
		Generation uint64
		Signal     pty.Signal
	}{sessionID, generation, signal}, &out)
	return err
}
func (m *RemoteManager) Clear(sessionID string) (uint64, error) {
	var out struct{ V0 uint64 }
	err := m.invoke(context.Background(), "Clear", struct{ Sessionid string }{sessionID}, &out)
	return out.V0, err
}
func (m *RemoteManager) ClearAtGeneration(sessionID string, expectedGeneration uint64) (uint64, error) {
	var out struct{ V0 uint64 }
	err := m.invoke(context.Background(), "ClearAtGeneration", struct {
		Sessionid          string
		Expectedgeneration uint64
	}{sessionID, expectedGeneration}, &out)
	return out.V0, err
}
func (m *RemoteManager) Close(ctx context.Context, sessionID string) (Snapshot, error) {
	var out struct{ V0 Snapshot }
	err := m.invoke(ctx, "Close", struct{ Sessionid string }{sessionID}, &out)
	return out.V0, err
}
func (m *RemoteManager) CloseAtGeneration(ctx context.Context, sessionID string, expectedGeneration uint64) (Snapshot, error) {
	var out struct{ V0 Snapshot }
	err := m.invoke(ctx, "CloseAtGeneration", struct {
		Sessionid          string
		Expectedgeneration uint64
	}{sessionID, expectedGeneration}, &out)
	return out.V0, err
}
func (m *RemoteManager) CloseUnattended(ctx context.Context, sessionID string) (Snapshot, error) {
	var out struct{ V0 Snapshot }
	err := m.invoke(ctx, "CloseUnattended", struct{ Sessionid string }{sessionID}, &out)
	return out.V0, err
}
func (m *RemoteManager) Restart(id string) (Snapshot, error) {
	return m.RestartContext(context.Background(), id)
}
func (m *RemoteManager) RestartAtGeneration(id string, generation uint64) (Snapshot, error) {
	return m.RestartAtGenerationContext(context.Background(), id, generation)
}
func (m *RemoteManager) RestartContext(ctx context.Context, id string) (Snapshot, error) {
	var out struct{ V0 Snapshot }
	err := m.invoke(ctx, "RestartContext", struct {
		Sessionid          string
		ManagedEnvironment []string
		Record             *recordings.StartRequest
	}{id, LaunchEnvironment(ctx), recordings.RequestFrom(ctx)}, &out)
	return out.V0, err
}
func (m *RemoteManager) RestartAtGenerationContext(ctx context.Context, id string, generation uint64) (Snapshot, error) {
	var out struct{ V0 Snapshot }
	err := m.invoke(ctx, "RestartAtGenerationContext", struct {
		Sessionid          string
		Expectedgeneration uint64
		ManagedEnvironment []string
	}{id, generation, LaunchEnvironment(ctx)}, &out)
	return out.V0, err
}
func (m *RemoteManager) Delete(sessionID string) error {
	var out struct{}
	err := m.invoke(context.Background(), "Delete", struct{ Sessionid string }{sessionID}, &out)
	return err
}
func (m *RemoteManager) DeleteAtGeneration(sessionID string, expectedGeneration uint64) error {
	var out struct{}
	err := m.invoke(context.Background(), "DeleteAtGeneration", struct {
		Sessionid          string
		Expectedgeneration uint64
	}{sessionID, expectedGeneration}, &out)
	return err
}
func (m *RemoteManager) Snapshot(sessionID string) (Snapshot, error) {
	var out struct{ V0 Snapshot }
	err := m.invoke(context.Background(), "Snapshot", struct{ Sessionid string }{sessionID}, &out)
	return out.V0, err
}
func (m *RemoteManager) SnapshotAtGeneration(sessionID string, expectedGeneration uint64) (Snapshot, error) {
	var out struct{ V0 Snapshot }
	err := m.invoke(context.Background(), "SnapshotAtGeneration", struct {
		Sessionid          string
		Expectedgeneration uint64
	}{sessionID, expectedGeneration}, &out)
	return out.V0, err
}
func (m *RemoteManager) List() []Snapshot {
	snapshots, _ := m.ListAll()
	return snapshots
}

// ListAll is List and whether it names every terminal of the machine, but for the oldest that are over (WithoutOldestClosed).
func (m *RemoteManager) ListAll() ([]Snapshot, bool) {
	var out struct {
		V0 []Snapshot
		V1 bool
	}
	err := m.invoke(context.Background(), "List", struct{}{}, &out)
	return out.V0, err == nil && out.V1
}
func (m *RemoteManager) Shutdown(ctx context.Context) error            { return nil }
func (m *RemoteManager) ShutdownForRecovery(ctx context.Context) error { return nil }

var ErrOwnerUnavailable = errors.New("terminal owner unavailable")

// Browser and Dimensions are intentionally absent from public participant JSON (snapshots reach the server, which
// decodes participants strictly). They cross the private owner boundary: Browser for live screen authorization,
// Dimensions for the window size rule.
type remoteParticipant struct {
	SourceMachineID string
	Participant
	Browser    bool
	Dimensions pty.Dimensions
}

func (p remoteParticipant) participant() Participant {
	v := p.Participant
	v.Browser, v.Dimensions, v.SourceMachineID = p.Browser, p.Dimensions, p.SourceMachineID
	return v
}
