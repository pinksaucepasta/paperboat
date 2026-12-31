package session

import (
	"context"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/history"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordings"
	"time"
)

// Service is the terminal boundary shared by the process owner and feature runtime.
// Shutdown on a remote service disconnects the runtime, never the owned processes.
type Service interface {
	ActiveWriters(sessionID string) ([]ActiveWriter, error)
	// ListAll is List and whether it names every terminal, but for the oldest that are over (WithoutOldestClosed).
	ListAll() ([]Snapshot, bool)
	ResourceCounts() map[string]uint64
	Create(ctx context.Context, request CreateRequest) (Snapshot, error)
	BeginUpdate(transactionID string) error
	EndUpdate(transactionID string) error
	Attach(sessionID, attachmentID string, fromSequence uint64) (AttachResult, error)
	AttachParticipant(sessionID string, participant Participant, fromSequence uint64) (AttachResult, error)
	AttachParticipantAtGeneration(sessionID string, participant Participant, fromSequence, expectedGeneration uint64) (AttachResult, error)
	AttachLive(sessionID, attachmentID string) (AttachResult, error)
	AttachLiveParticipant(sessionID string, participant Participant) (AttachResult, error)
	AttachLiveParticipantAtGeneration(sessionID string, participant Participant, expectedGeneration uint64) (AttachResult, error)
	BrowserScreenAttachment(sessionID, attachmentID, accountID, clientID string, expectedGeneration uint64) ([]byte, uint64, error)
	History(sessionID string, request HistoryRequest) (protocol.TerminalHistoryPage, error)
	BrowserReplayAttachment(sessionID, attachmentID, accountID, clientID string, expectedGeneration, fromSequence uint64) ([]history.Event, uint64, error)
	DetachAttachment(sessionID, attachmentID string, lease uint64) error
	WaitNextAttachment(ctx context.Context, sessionID, attachmentID string, from, lease uint64) (history.Event, error)
	Detach(sessionID, attachmentID string) error
	DetachParticipantAtGeneration(sessionID, attachmentID, accountID, clientID string, expectedGeneration, lease uint64) error
	AttachmentOwnedBy(sessionID, attachmentID, accountID, clientID string) bool
	IssueResume(sessionID, attachmentID string, lease uint64, resource string) ([]byte, error)
	ResumeAttachment(sessionID string, request ResumeRequest) (AttachResult, error)
	Next(sessionID, attachmentID string) (history.Event, bool, error)
	WaitNext(ctx context.Context, sessionID, attachmentID string, from uint64) (history.Event, error)
	Acknowledge(sessionID, attachmentID string, nextSequence uint64) error
	AcknowledgeAtGeneration(sessionID, attachmentID string, nextSequence, expectedGeneration uint64) error
	AttachmentStatus(sessionID, attachmentID string) (AttachmentState, uint64, error)
	Write(sessionID string, key InputKey, data []byte) (InputDecision, error)
	Interrupt(sessionID string, key InputKey, data byte) bool
	InputSequence(sessionID, clientID, attachmentID string, generation uint64) (uint64, error)
	WriteStream(sessionID, attachmentID string, generation uint64, data []byte) error
	QueryInput(sessionID string, key InputKey) (InputDecision, error)
	Resize(sessionID, attachmentID string, dimensions pty.Dimensions) error
	ResizeParticipantAtGeneration(sessionID, attachmentID, accountID, clientID string, expectedGeneration uint64, dimensions pty.Dimensions) error
	ActivateParticipantAtGeneration(sessionID, attachmentID, accountID, clientID string, expectedGeneration uint64) error
	ShowParticipant(sessionID, attachmentID, accountID, clientID string, expectedGeneration uint64, visible bool) error
	Signal(sessionID string, generation uint64, signal pty.Signal) error
	Clear(sessionID string) (uint64, error)
	ClearAtGeneration(sessionID string, expectedGeneration uint64) (uint64, error)
	Close(ctx context.Context, sessionID string) (Snapshot, error)
	CloseAtGeneration(ctx context.Context, sessionID string, expectedGeneration uint64) (Snapshot, error)
	CloseUnattended(ctx context.Context, sessionID string) (Snapshot, error)
	Restart(sessionID string) (Snapshot, error)
	RestartAtGeneration(sessionID string, expectedGeneration uint64) (Snapshot, error)
	RestartContext(ctx context.Context, sessionID string) (Snapshot, error)
	RestartAtGenerationContext(ctx context.Context, sessionID string, expectedGeneration uint64) (Snapshot, error)
	Delete(sessionID string) error
	DeleteAtGeneration(sessionID string, expectedGeneration uint64) error
	Snapshot(sessionID string) (Snapshot, error)
	SnapshotAtGeneration(sessionID string, expectedGeneration uint64) (Snapshot, error)
	List() []Snapshot
	StartRecording(sessionID string, request recordings.StartRequest) (recordings.State, error)
	StopRecording(sessionID, actorAccountID, reason string) (recordings.Meta, error)
	Recordings() ([]recordings.Meta, error)
	RecordingSegment(recordingID string, index uint32) ([]byte, error)
	PruneRecordings(teamID string, retention time.Duration, quotaBytes int64) ([]recordings.Meta, error)
	CloseInterruptedRecording(recordingID string) (recordings.Meta, error)
	Shutdown(ctx context.Context) error
	ShutdownForRecovery(ctx context.Context) error
}
