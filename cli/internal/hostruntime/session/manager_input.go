package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
)

func (m *Manager) Write(sessionID string, key InputKey, data []byte) (InputDecision, error) {
	return m.WriteContext(context.Background(), sessionID, key, data)
}

func (m *Manager) WriteContext(ctx context.Context, sessionID string, key InputKey, data []byte) (InputDecision, error) {
	session, err := m.get(sessionID)
	if err != nil {
		return InputDecision{}, err
	}
	// Input orders only against other input. It never takes opMu, which output capture holds for
	// every PTY chunk: under a flood (yes) a keystroke or Ctrl-C would never get it. The live
	// process is published atomically and cleared before Closing, so a running generation is all
	// input needs; the journal and fanout have their own locks.
	byPerson := typed(data)
	if !byPerson {
		session.questions.afterReply(ctx)
	}
	if err := pty.LockInput(ctx, &session.inputMu); err != nil {
		return InputDecision{}, err
	}
	defer session.inputMu.Unlock()
	live := session.liveProcess.Load()
	interrupt := session.interrupt.Load()
	var process io.Writer = deliveredInput{}
	if live != nil && key.Generation == live.generation {
		process = live.process
	} else if _, generation := session.lifecycle.Snapshot(); live != nil || !interruptKilledGeneration(interrupt, key, generation) {
		return InputDecision{}, &StaleGenerationError{CurrentGeneration: generation}
	}
	if interrupt != nil && sameInputCursor(*interrupt, key) && key.InputSequence != 0 {
		// Interrupt already delivered this key; input queued before it was discarded with the tty queue.
		switch {
		case key.InputSequence < interrupt.InputSequence:
			process = discardedInput{}
		case key.InputSequence == interrupt.InputSequence:
			process = deliveredInput{}
			session.interrupt.CompareAndSwap(interrupt, nil)
		default:
			session.interrupt.CompareAndSwap(interrupt, nil)
		}
	}
	if attachmentState, _, err := session.fanout.Status(key.AttachmentID); err != nil || attachmentState != Attached {
		return InputDecision{}, ErrInvalidInput
	}
	if byPerson {
		m.noteWindowActivity(session, key.AttachmentID)
	}
	key, _ = normalizeInputKey(key)
	if _, queryErr := session.inputs.Query(key); queryErr == nil {
		return session.inputs.Write(key, data, contextInputWriter{ctx: ctx, writer: process})
	} else if !errors.Is(queryErr, ErrInputUnknown) {
		return InputDecision{}, queryErr
	}
	// The decision lives in memory only: the process that holds it also holds the PTY, so a crash ends the generation and no
	// resend can match it. A disk write here made every key wait for an fsync (1-6 s echo on a machine with slow storage).
	// Again right before the write: a Ctrl-C that landed since the first check discards this frame too.
	if now := session.interrupt.Load(); now != nil && sameInputCursor(*now, key) && key.InputSequence != 0 && key.InputSequence < now.InputSequence {
		process = discardedInput{}
	}
	decision, err := session.inputs.Write(key, data, session.inputWriter(contextInputWriter{ctx: ctx, writer: process}, byPerson))
	if err != nil {
		return decision, err
	}
	if byPerson && decision.Status != InputUncertain && decision.BytesWritten > 0 {
		session.sizes.noteInput(key.AttachmentID, time.Now().UTC())
	}
	if len(data) == 1 && data[0] == 0x03 && decision.Status == InputAccepted {
		session.answerInterrupt(key, &decision)
	}
	return decision, nil
}

type interrupter interface {
	Interrupt(byte, func()) (bool, error)
}

// Interrupt delivers a lone interrupt key (key.InputSequence) ahead of input stuck behind a program that never reads:
// a paste fills the tty queue and the key would wait behind it. When the terminal treats data as its interrupt, the
// stuck write stops, the queue is flushed, the foreground group gets SIGINT, and the journal later records input
// queued before key as discarded and key itself as delivered. It reports false when key must be written normally.
func (m *Manager) Interrupt(sessionID string, key InputKey, data byte) bool {
	session, err := m.get(sessionID)
	if err != nil || key.InputSequence == 0 {
		return false
	}
	live := session.liveProcess.Load()
	if live == nil || key.Generation != live.generation {
		return false
	}
	process, ok := live.process.(interrupter)
	if !ok {
		return false
	}
	through := session.fanout.PublishedEnd() // what is queued now predates the interrupt; the prompt after it does not
	handled, err := process.Interrupt(data, func() { session.interrupt.Store(&key) })
	if err != nil {
		observeSessionFailure(session, "input", classifySessionFailure("input", err))
	}
	discarded := false
	if handled {
		for _, id := range session.fanout.DiscardPendingOutput(through) {
			discarded = discarded || id == key.AttachmentID
		}
		// A viewer another Ctrl-C resynced a moment ago, whose screen has not been sent yet, is resynced for this key too.
		discarded = discarded || session.fanout.Lagged(key.AttachmentID)
	}
	session.interruptMu.Lock()
	if session.interrupts == nil {
		session.interrupts = map[string]interruptRecord{}
	}
	session.interrupts[key.AttachmentID] = interruptRecord{key: key, through: through, discarded: discarded}
	session.interruptMu.Unlock()
	return handled
}

// interruptRecord is what Interrupt did for one key, so the answer to that key says it.
type interruptRecord struct {
	key       InputKey
	through   uint64
	discarded bool
}

// answerInterrupt fills a lone Ctrl-C's decision with the cut Interrupt made for it. With no record (a Ctrl-C that
// was written normally: an idle unix shell, raw mode) nothing was discarded and the cut is the current end of output.
func (s *managedSession) answerInterrupt(key InputKey, decision *InputDecision) {
	s.interruptMu.Lock()
	record, found := s.interrupts[key.AttachmentID]
	matches := found && record.key.InputSequence != 0 && sameInputCursor(record.key, key) && record.key.InputSequence == key.InputSequence
	if matches {
		delete(s.interrupts, key.AttachmentID)
	}
	s.interruptMu.Unlock()
	if matches {
		decision.InterruptThrough, decision.InterruptDiscarded = record.through, record.discarded
		return
	}
	decision.InterruptThrough = s.fanout.PublishedEnd()
	// Written normally because the worker was not stuck on input: in a cooked terminal that byte is still the interrupt, and over
	// a flood the viewer is megabytes behind (X-24: `yes` and Ctrl-C painted 19 MB for 60 s; only a stuck paste ever reached
	// Interrupt). A viewer whose output was not a flood keeps its stream.
	if slices.Contains(s.fanout.DiscardPendingOutput(decision.InterruptThrough), key.AttachmentID) {
		decision.InterruptDiscarded = true
	}
}

func sameInputCursor(a, b InputKey) bool {
	return a.ClientID == b.ClientID && a.AttachmentID == b.AttachmentID && a.Generation == b.Generation
}

// interruptKilledGeneration reports that key is the Ctrl-C Interrupt delivered and the program it stopped is gone
// already: its own write lands as the session finishes, which is an answer ("delivered"), not a stale generation.
func interruptKilledGeneration(interrupt *InputKey, key InputKey, generation uint64) bool {
	return interrupt != nil && key.Generation == generation && sameInputCursor(*interrupt, key) && key.InputSequence != 0 && key.InputSequence == interrupt.InputSequence
}

// deliveredInput stands in for the PTY once Interrupt has delivered the byte.
type deliveredInput struct{}

func (deliveredInput) Write(data []byte) (int, error) { return len(data), nil }

// discardedInput stands in for the PTY for input an interrupt discarded before it was written.
type discardedInput struct{}

func (discardedInput) Write([]byte) (int, error) { return 0, pty.ErrInterrupted }

// InputSequence returns the highest sequence recorded for an attachment. The
// stream server uses it when rebinding a persistent attachment after a
// transport reconnect so a duplicate delivery is answered from the journal.
func (m *Manager) InputSequence(sessionID, clientID, attachmentID string, generation uint64) (uint64, error) {
	session, err := m.get(sessionID)
	if err != nil {
		return 0, err
	}
	return session.inputs.LastSequence(clientID, attachmentID, generation), nil
}

// WriteStream writes ordered live terminal input without creating an
// idempotency decision. Stream input is never replayed after disconnection.
func (m *Manager) WriteStream(sessionID, attachmentID string, generation uint64, data []byte) error {
	return m.WriteStreamContext(context.Background(), sessionID, attachmentID, generation, data)
}

func (m *Manager) WriteStreamContext(ctx context.Context, sessionID, attachmentID string, generation uint64, data []byte) error {
	if len(data) == 0 || len(data) > 256<<10 {
		return ErrInvalidInput
	}
	session, err := m.get(sessionID)
	if err != nil {
		return err
	}
	byPerson := typed(data)
	if !byPerson {
		session.questions.afterReply(ctx)
	}
	if err := pty.LockInput(ctx, &session.inputMu); err != nil {
		return err
	}
	defer session.inputMu.Unlock()
	live := session.liveProcess.Load()
	if live == nil || generation != live.generation {
		_, currentGeneration := session.lifecycle.Snapshot()
		return &StaleGenerationError{CurrentGeneration: currentGeneration}
	}
	if !session.fanout.IsAttached(attachmentID) {
		return ErrInvalidInput
	}
	if byPerson {
		m.noteWindowActivity(session, attachmentID)
	}
	n, writeErr := session.inputWriter(contextInputWriter{ctx: ctx, writer: live.process}, byPerson).Write(data)
	if writeErr != nil {
		return writeErr
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	if byPerson && n > 0 {
		session.sizes.noteInput(attachmentID, time.Now().UTC())
	}
	return nil
}

func (m *Manager) QueryInput(sessionID string, key InputKey) (InputDecision, error) {
	session, err := m.get(sessionID)
	if err != nil {
		return InputDecision{}, err
	}
	return session.inputs.Query(key)
}

func (m *Manager) Resize(sessionID, attachmentID string, dimensions pty.Dimensions) error {
	return m.resize(sessionID, attachmentID, "", "", 0, &dimensions)
}

func (m *Manager) ResizeParticipantAtGeneration(sessionID, attachmentID, accountID, clientID string, expectedGeneration uint64, dimensions pty.Dimensions) error {
	return m.resize(sessionID, attachmentID, accountID, clientID, expectedGeneration, &dimensions)
}

// ActivateParticipantAtGeneration records that the attachment's window is in use (it was clicked), which makes it
// the window that sets the PTY size if it controls. Typing counts the same way, without a call.
func (m *Manager) ActivateParticipantAtGeneration(sessionID, attachmentID, accountID, clientID string, expectedGeneration uint64) error {
	return m.resize(sessionID, attachmentID, accountID, clientID, expectedGeneration, nil)
}

// ShowParticipant records whether the attachment's window is on screen: what a program finished counts as seen there,
// and nobody is called to a terminal they look at.
func (m *Manager) ShowParticipant(sessionID, attachmentID, accountID, clientID string, expectedGeneration uint64, visible bool) error {
	session, err := m.get(sessionID)
	if err != nil {
		return err
	}
	session.opMu.Lock()
	defer session.opMu.Unlock()
	_, generation := session.lifecycle.Snapshot()
	p, ok := session.participants[attachmentID]
	if !ok {
		return ErrInvalidInput
	}
	if expectedGeneration != 0 && (generation != expectedGeneration || p.AccountID != accountID || p.ClientID != clientID) {
		return ErrStaleGeneration
	}
	if p.Role != "owner" {
		return nil
	}
	if session.visible == nil {
		session.visible = map[string]bool{}
	}
	session.visible[attachmentID] = visible || session.visible[attachmentID]
	session.snapshotLocked() // what this window shows, or showed until now, is seen
	session.visible[attachmentID] = visible
	return nil
}

// resize applies a window's reported size (nil: only its activity) under the rule of windowSizes: the PTY follows the
// controller window that was last active, so a resize from any other window is stored and not applied.
func (m *Manager) resize(sessionID, attachmentID, accountID, clientID string, expectedGeneration uint64, dimensions *pty.Dimensions) error {
	session, err := m.get(sessionID)
	if err != nil {
		return err
	}
	session.resizeMu.Lock()
	defer session.resizeMu.Unlock()
	session.opMu.Lock()
	defer session.opMu.Unlock()
	if expectedGeneration != 0 {
		_, generation := session.lifecycle.Snapshot()
		p, ok := session.participants[attachmentID]
		if generation != expectedGeneration || !ok || p.AccountID != accountID || p.ClientID != clientID {
			return ErrStaleGeneration
		}
	}
	attachmentState, _, statusErr := session.fanout.Status(attachmentID)
	if statusErr != nil || attachmentState != Attached {
		return ErrInvalidInput
	}
	// The program has ended: there is no window to size. An error here ends the client's whole connection, before its
	// stream says the terminal ended, so it reattached, sent its size and was dropped again, for ever.
	if session.process == nil {
		return nil
	}
	if dimensions != nil {
		session.sizes.report(attachmentID, *dimensions)
	} else {
		session.sizes.touch(attachmentID, time.Now())
	}
	return m.applyWindowSizeLocked(session)
}

// applyWindowSizeLocked requires resizeMu and opMu; it returns with opMu held.
func (m *Manager) applyWindowSizeLocked(session *managedSession) error {
	if session.process == nil {
		return nil
	}
	process := session.process
	_, generation := session.lifecycle.Snapshot()
	controller, dimensions, ok := session.sizes.controller()
	session.fanout.SetController(controller)
	if !ok || session.command.Dimensions == dimensions {
		return nil
	}
	session.opMu.Unlock()
	err := process.Resize(dimensions)
	// Serialize the geometry write with lifecycle writes, without making a
	// stalled resize prevent close/restart of this generation.
	session.operationMu.Lock()
	defer session.operationMu.Unlock()
	session.outputMu.Lock()
	defer session.outputMu.Unlock()
	session.opMu.Lock()
	_, current := session.lifecycle.Snapshot()
	if session.process == nil {
		return nil // it ended while the size was being set
	}
	if session.process != process || current != generation {
		return ErrStaleGeneration
	}
	if err != nil {
		return err
	}
	if err := m.checkRetiring(); err != nil {
		return err
	}
	session.command.Dimensions = dimensions
	if session.screen != nil {
		session.screen.Resize(int(dimensions.Columns), int(dimensions.Rows))
	}
	if session.recordings != nil {
		session.recordings.Resize(session.id, time.Now(), dimensions.Columns, dimensions.Rows)
	}
	resizeOutput := []byte(fmt.Sprintf("\x1b[8;%d;%dt", dimensions.Rows, dimensions.Columns))
	event, err := session.history.Append(2, resizeOutput)
	if err != nil {
		return err
	}
	session.archive.append(event.StartSequence, resizeOutput, dimensions, session.modes.Modes())
	_, _ = session.fanout.PublishOwned(event)
	m.queueOutputPersistence(session, event)
	return m.persist(context.Background(), session)
}

func (m *Manager) Signal(sessionID string, generation uint64, signal pty.Signal) error {
	session, err := m.get(sessionID)
	if err != nil {
		return err
	}
	session.opMu.Lock()
	defer session.opMu.Unlock()
	state, current := session.lifecycle.Snapshot()
	if state != Running || generation != current || session.process == nil {
		return ErrStaleGeneration
	}
	process := session.process
	session.opMu.Unlock()
	err = process.Signal(signal)
	session.opMu.Lock()
	return err
}

func (m *Manager) Clear(sessionID string) (uint64, error) {
	return m.clearAtGeneration(sessionID, 0)
}

func (m *Manager) ClearAtGeneration(sessionID string, expectedGeneration uint64) (uint64, error) {
	if expectedGeneration == 0 {
		return 0, ErrInvalidInput
	}
	return m.clearAtGeneration(sessionID, expectedGeneration)
}

func (m *Manager) clearAtGeneration(sessionID string, expectedGeneration uint64) (uint64, error) {
	session, err := m.get(sessionID)
	if err != nil {
		return 0, err
	}
	session.operationMu.Lock()
	defer session.operationMu.Unlock()
	session.opMu.Lock()
	defer session.opMu.Unlock()
	if err := m.checkRetiring(); err != nil {
		return 0, err
	}
	_, generation := session.lifecycle.Snapshot()
	if expectedGeneration != 0 && generation != expectedGeneration {
		return 0, &StaleGenerationError{CurrentGeneration: generation}
	}
	if err := m.clearOutputLocked(context.Background(), session, false); err != nil {
		return 0, err
	}
	_, latest, _ := session.history.Bounds()
	return latest, nil
}

// clearOutputLocked removes the replay tail without deleting the stable
// session identity. Callers hold opMu and have stopped output persistence for
// terminal states; an explicit live Clear may race only with a later append.
func (m *Manager) clearOutputLocked(ctx context.Context, session *managedSession, stopped bool) error {
	session.opMu.Unlock()
	session.outputMu.Lock()
	defer session.outputMu.Unlock()
	session.opMu.Lock()
	_, latest, _ := session.history.Bounds()
	var clearErr error
	if m.config.Store != nil {
		session.opMu.Unlock()
		if stopped {
			clearErr = m.config.Store.ClearStoppedOutput(ctx, session.id, latest)
		} else {
			clearErr = m.config.Store.ClearOutput(ctx, session.id, latest)
		}
		session.opMu.Lock()
	}
	if clearErr == nil || stopped {
		// A stopped terminal must not offer its old output to a new attach,
		// even if durable cleanup failed. Recovery retries durable deletion.
		session.history.Clear()
		session.archive.clear()
		if stopped {
			session.fanout.Release()
		}
	}
	if stopped && session.screen != nil {
		session.screen.Dispose()
		session.screen = nil
		session.continuation.reset()
	}
	return classifySessionFailure("lifecycle", clearErr)
}
