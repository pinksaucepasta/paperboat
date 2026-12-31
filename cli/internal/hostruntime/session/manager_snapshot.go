package session

import (
	"context"
	"io"
	"slices"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	"github.com/pinksaucepasta/paperboat/shared/sessionname"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

func (m *Manager) Snapshot(sessionID string) (Snapshot, error) {
	return m.SnapshotAtGeneration(sessionID, 0)
}

func (m *Manager) SnapshotAtGeneration(sessionID string, expectedGeneration uint64) (Snapshot, error) {
	session, err := m.get(sessionID)
	if err != nil {
		return Snapshot{}, err
	}
	session.opMu.Lock()
	snapshot := session.snapshotLocked()
	process := session.process
	session.opMu.Unlock()
	if expectedGeneration != 0 && snapshot.Generation != expectedGeneration {
		return Snapshot{}, &StaleGenerationError{CurrentGeneration: snapshot.Generation}
	}
	// Native observation is request-time only, outside the output/input lock.
	if observer, ok := process.(interface{ Identification() pty.Identification }); ok && (snapshot.State == Running || snapshot.State == Closing) {
		observed := observer.Identification()
		session.opMu.Lock()
		state, generation := session.lifecycle.Snapshot()
		current := session.process == process && generation == snapshot.Generation && (state == Running || state == Closing)
		session.opMu.Unlock()
		if current {
			snapshot.ForegroundProcess = cleanIdentification(observed.ForegroundProcess, 128)
			if observed.CurrentDirectory != "" {
				snapshot.CurrentDirectory = cleanIdentification(observed.CurrentDirectory, 1024)
			}
		} else {
			return m.SnapshotAtGeneration(sessionID, expectedGeneration)
		}
	}
	return snapshot, nil
}

func (m *Manager) List() []Snapshot {
	m.mu.RLock()
	sessions := make([]*managedSession, 0, len(m.sessions))
	for _, session := range m.sessions {
		sessions = append(sessions, session)
	}
	m.mu.RUnlock()
	snapshots := make([]Snapshot, 0, len(sessions))
	for _, session := range sessions {
		if snapshot, err := m.Snapshot(session.id); err == nil {
			snapshots = append(snapshots, snapshot)
		}
	}
	sort.Slice(snapshots, func(i, j int) bool { return snapshots[i].Name < snapshots[j].Name })
	return snapshots
}

// ListAll is List, which has every session of this process.
func (m *Manager) ListAll() ([]Snapshot, bool) { return m.List(), true }

// MaxListedRecords is how many terminals a list has room for: the server takes no longer report from a machine.
const MaxListedRecords = terminalprotocol.MaxListedTerminals

// HoldsProcess is false for a terminal that is over: closed, or its shell ended by itself, which people see as closed
// too. Both stay for 30 days or longer and count towards nothing.
func (s State) HoldsProcess() bool { return s != Closed && s != Exited && s != Deleted }

// WithoutOldestClosed is a list that fits: the oldest terminals that are over are left out, not deleted.
func WithoutOldestClosed(snapshots []Snapshot) []Snapshot {
	excess := len(snapshots) - MaxListedRecords
	if excess <= 0 {
		return snapshots
	}
	var closed []Snapshot
	for _, snapshot := range snapshots {
		if !snapshot.State.HoldsProcess() {
			closed = append(closed, snapshot)
		}
	}
	slices.SortFunc(closed, func(a, b Snapshot) int { return a.endedAt().Compare(b.endedAt()) })
	leftOut := make(map[string]bool, excess)
	for _, snapshot := range closed[:min(excess, len(closed))] {
		leftOut[snapshot.ID] = true
	}
	return slices.DeleteFunc(snapshots, func(snapshot Snapshot) bool { return leftOut[snapshot.ID] })
}

func (s Snapshot) endedAt() time.Time {
	if s.Exit == nil {
		return time.Time{}
	}
	return s.Exit.ExitedAt
}

func (m *Manager) get(sessionID string) (*managedSession, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	session, ok := m.sessions[sessionID]
	if !ok {
		return nil, ErrSessionUnknown
	}
	return session, nil
}

// typingFor is how long after a key somebody still counts as typing: a pause between words is no change to report.
const typingFor = 3 * time.Second

func (s *managedSession) snapshotLocked() Snapshot {
	state, generation := s.lifecycle.Snapshot()
	earliest, latest, _ := s.history.Bounds()
	snapshot := Snapshot{ID: s.id, Name: s.name, CWD: s.command.CWD, Dimensions: s.command.Dimensions, State: state, Generation: generation, EarliestSequence: earliest, LatestSequence: latest, TerminalModes: s.modes.Modes()}
	snapshot.Title = s.identification.title
	if state == Running || state == Closing {
		snapshot.CurrentDirectory = s.identification.directory
	} else {
		s.identification.status.programEnded()
	}
	for _, participant := range s.participants {
		state, _, err := s.fanout.Status(participant.AttachmentID)
		if err == nil && state == Attached {
			snapshot.Participants = append(snapshot.Participants, participant)
		}
	}
	for i := range snapshot.Participants {
		p := &snapshot.Participants[i]
		p.Typing = len(snapshot.Participants) > 1 && p.window() && time.Since(s.sizes.inputTime(p.AttachmentID)) < typingFor
	}
	sort.Slice(snapshot.Participants, func(i, j int) bool {
		return snapshot.Participants[i].AttachmentID < snapshot.Participants[j].AttachmentID
	})
	snapshot.Status, snapshot.Notice = s.statusLocked(snapshot.Participants, time.Now())
	if state != Running { // over: nobody is called to it
		snapshot.Notice = ""
	}
	if s.exit != nil {
		exit := *s.exit
		snapshot.Exit = &exit
	}
	if s.recordings != nil {
		snapshot.Recording = s.recordings.State(s.id)
	}
	return snapshot
}

// statusLocked is what the program says about its work, after what ended or was looked at since. Only the owner's eyes
// count: a teammate who watches does not answer for them. attached is who is attached now.
func (s *managedSession) statusLocked(attached []Participant, now time.Time) (*terminaldetails.Status, string) {
	status := &s.identification.status
	if len(status.records) == 0 {
		status.notice = ""
		return nil, ""
	}
	status.endGroups()
	looking, present, typedAt := false, false, time.Time{}
	for _, participant := range attached {
		if participant.Role != "owner" {
			continue
		}
		typed := s.sizes.inputTime(participant.AttachmentID)
		if typed.After(typedAt) {
			typedAt = typed
		}
		visible, says := s.visible[participant.AttachmentID]
		looking = looking || visible
		present = present || !says && now.Sub(typed) < typedRecently
	}
	status.lookedAt(looking, typedAt)
	return status.shown(), status.noticeAt(now, present)
}

func (s *managedSession) storeRecordLocked() store.Session {
	snapshot := s.snapshotLocked()
	record := store.Session{ID: snapshot.ID, Name: snapshot.Name, CWD: snapshot.CWD, CommandPath: s.command.Path, CommandArgs: append([]string(nil), s.command.Args...), CommandEnv: append([]string(nil), s.command.Env...), Columns: snapshot.Dimensions.Columns, Rows: snapshot.Dimensions.Rows, State: string(snapshot.State), Generation: snapshot.Generation, EarliestSequence: snapshot.EarliestSequence, LatestSequence: snapshot.LatestSequence}
	if snapshot.Exit != nil {
		code := snapshot.Exit.Code
		record.ExitCode, record.ExitSignal = &code, snapshot.Exit.Signal
		exitedAt := snapshot.Exit.ExitedAt
		record.ExitedAt = &exitedAt
	}
	return record
}

// persist requires opMu and lifecycle serialization (or an unpublished session).
// It returns with opMu held; disk never owns the state lock.
func (m *Manager) persist(ctx context.Context, session *managedSession) error {
	if m.config.Store == nil {
		return nil
	}
	record, expected := session.storeRecordLocked(), session.persistedState
	session.opMu.Unlock()
	err := m.config.Store.UpdateSession(ctx, session.id, string(expected), record)
	session.opMu.Lock()
	if err == nil {
		session.persistedState = State(record.State)
	}
	return classifySessionFailure("lifecycle", err)
}

func randomID(random io.Reader) (string, error) {
	id, err := uuid.NewRandomFromReader(random)
	if err != nil {
		return "", err
	}
	return "terminal_" + id.String(), nil
}

// ValidSessionName is shared by creation and duplicate-launch preflight. It accepts what the server and the CLI accept
// (shared/sessionname: any text a person types); "default" stays creatable here because it is the host's own session name.
func ValidSessionName(name string) bool {
	return name == "default" || sessionname.Validate(name) == nil
}
