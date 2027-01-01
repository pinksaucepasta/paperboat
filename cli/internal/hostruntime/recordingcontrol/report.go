package recordingcontrol

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/offlineaudit"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordings"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
)

// ledger records the last report kind queued for each recording still on the machine, plus why
// this runtime deleted the ones it pruned. Its size follows the recordings directory, which the
// disk quota bounds.
type ledger struct {
	path    string
	mu      sync.Mutex
	Sent    map[string]string `json:"sent"`
	Deleted map[string]string `json:"deleted,omitempty"`
	// Archived is how many leading segments of each recording need no copy: they are in the team bucket, pruned or personal.
	Archived map[string]int `json:"archived,omitempty"`
	// Sessions is the recording scope of each terminal session on the machine (Controller.sessionWorkspace).
	Sessions map[string]string `json:"sessions,omitempty"`
}

func openLedger(path string) (*ledger, error) {
	l := &ledger{path: path, Sent: map[string]string{}, Deleted: map[string]string{}, Archived: map[string]int{}, Sessions: map[string]string{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the recording report ledger: %w", err)
	}
	if json.Unmarshal(data, l) != nil || l.Sent == nil {
		// Unreadable: every recording is reported again; event ids are stable, so the server
		// counts the repeats as duplicates.
		l.Sent, l.Deleted = map[string]string{}, map[string]string{}
	}
	if l.Deleted == nil {
		l.Deleted = map[string]string{}
	}
	if l.Archived == nil {
		l.Archived = map[string]int{}
	}
	if l.Sessions == nil {
		l.Sessions = map[string]string{}
	}
	return l, nil
}

func (l *ledger) save() error {
	encoded, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return atomicfile.Write(l.path, encoded, atomicfile.CurrentOwnerOptions(0o600))
}

// eventID is stable per recording and kind, so a report queued twice is one event on the server.
func eventID(recordingID, kind string) string {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte("paperboat-recording:"+recordingID+":"+kind)).String()
}

func started(meta recordings.Meta) wire.Report {
	kind := meta.Kind
	if kind == "" {
		kind = wire.KindTerminal
	}
	return wire.Report{RecordingID: meta.ID, TeamID: meta.TeamID, SessionID: meta.SessionID, Trigger: meta.Trigger, ActorAccountID: meta.StartedBy, KeyGeneration: meta.KeyGeneration, Accounts: meta.Accounts, StartedAt: meta.StartedAt,
		Kind: kind, NameSealed: meta.NameSealed, CommandSealed: meta.CommandSealed, KeySealed: meta.KeySealed, RunAs: meta.RunAs}
}

func stopped(meta recordings.Meta) wire.Report {
	report := wire.Report{RecordingID: meta.ID, Reason: meta.EndReason, Accounts: meta.Accounts, Bytes: meta.Bytes, Segments: int64(meta.Segments)}
	if meta.ExitCode != nil {
		code := int32(*meta.ExitCode) // a Windows code above MaxInt32 keeps its bits, as the wire documents
		report.ExitCode = &code
	}
	if meta.Kind != wire.KindExec {
		report.CommandSealed = meta.CommandSealed // the window title may have changed since the start
	}
	if meta.EndReason == recordings.ReasonStopped {
		report.ActorAccountID = meta.StoppedBy
	}
	if meta.EndedAt != nil {
		report.EndedAt = *meta.EndedAt
	}
	return report
}

// skippedReport marks a recording whose started report Paperboat would refuse: it was never reported, so nothing
// after it (stopped, deleted) is either.
const skippedReport = "skipped"

// errReportSkipped is a report Paperboat would refuse (older than its window): skipped, so it never blocks the ones
// after it.
var errReportSkipped = errors.New("recording report skipped")

// queue puts one report in the audit queue, or answers errReportSkipped.
func (c *Controller) queue(kind string, report wire.Report) error {
	if err := report.Validate(kind, c.config.Now()); err != nil {
		diagnosticlog.TryWarn("a recording report was skipped", "kind", kind, "error", err)
		return errReportSkipped
	}
	return c.config.Audit.Record(offlineaudit.Event{EventID: eventID(report.RecordingID, kind), Kind: kind, Recording: &report})
}

// report sends what changed since the last pass: recordings started, stopped and deleted. An open
// recording whose session no longer runs (its host process died) is closed first.
func (c *Controller) report() {
	metas, err := c.config.Sessions.Recordings()
	if err != nil {
		return
	}
	c.ledger.mu.Lock()
	defer c.ledger.mu.Unlock()
	changed := false
	present := make(map[string]bool, len(metas))
	openExecs := map[string]bool{}
	for _, meta := range metas {
		openExecs[meta.SessionID] = meta.EndedAt == nil && meta.Kind == wire.KindExec
	}
	for operationID := range c.execUnanswered {
		if !openExecs[operationID] {
			delete(c.execUnanswered, operationID) // its recording ended another way
		}
	}
	for _, meta := range metas {
		present[meta.ID] = true
		if meta.EndedAt == nil && meta.Kind == wire.KindExec {
			if c.execEnded(meta.SessionID) {
				if closed, err := c.config.Sessions.CloseInterruptedRecording(meta.ID); err == nil {
					meta = closed
				}
			}
		} else if meta.EndedAt == nil {
			snapshot, err := c.config.Sessions.Snapshot(meta.SessionID)
			if errors.Is(err, session.ErrSessionUnknown) || err == nil && snapshot.State != session.Running && snapshot.State != session.Closing {
				if closed, err := c.config.Sessions.CloseInterruptedRecording(meta.ID); err == nil {
					meta = closed
				}
			}
		}
		sent := c.ledger.Sent[meta.ID]
		if sent == "" {
			err := c.queue(wire.KindStarted, started(meta))
			if errors.Is(err, errReportSkipped) {
				c.ledger.Sent[meta.ID], changed = skippedReport, true
				continue
			}
			if err != nil {
				break // the audit queue is full: retry on the next pass
			}
			sent, changed = wire.KindStarted, true
		}
		if meta.EndedAt != nil && sent == wire.KindStarted {
			if err := c.queue(wire.KindStopped, stopped(meta)); err != nil && !errors.Is(err, errReportSkipped) {
				c.ledger.Sent[meta.ID] = sent
				break
			}
			sent, changed = wire.KindStopped, true
		}
		c.ledger.Sent[meta.ID] = sent
	}
	for id, sent := range c.ledger.Sent {
		if present[id] {
			continue
		}
		if sent == skippedReport { // Paperboat never had it
			delete(c.ledger.Sent, id)
			delete(c.ledger.Deleted, id)
			changed = true
			continue
		}
		reason := c.ledger.Deleted[id]
		if reason == "" {
			reason = recordings.ReasonQuota // a recording deleted to make room for another
		}
		if err := c.queue(wire.KindDeleted, wire.Report{RecordingID: id, Reason: reason}); err != nil && !errors.Is(err, errReportSkipped) {
			break
		}
		delete(c.ledger.Sent, id)
		delete(c.ledger.Deleted, id)
		changed = true
	}
	for id := range c.ledger.Archived {
		if !present[id] {
			delete(c.ledger.Archived, id) // its files are gone; the bucket keeps its own copy
			changed = true
		}
	}
	for id := range c.ledger.Deleted {
		if c.ledger.Sent[id] == "" {
			delete(c.ledger.Deleted, id) // pruned before it was ever reported
		}
	}
	if changed {
		if err := c.ledger.save(); err != nil {
			diagnosticlog.TryWarn("the recording report ledger could not be saved; reports may repeat", "error", err)
		}
	}
}

// prune applies each workspace's retention and disk quota to its own recordings, and forgets the workspace of sessions
// that are gone. A workspace that left the machine leaves its recordings here: the first policy's limits apply to them.
func (c *Controller) prune() {
	policies := c.config.Policies.Current()
	metas, err := c.config.Sessions.Recordings()
	if err != nil || len(policies) == 0 {
		return
	}
	var deleted []recordings.Meta
	seen := map[string]bool{}
	for _, meta := range metas {
		if seen[meta.TeamID] {
			continue
		}
		seen[meta.TeamID] = true
		policy := policies.of(meta.TeamID)
		if policy.TeamID == "" {
			policy = policies[0]
		}
		if policy.RetentionDays <= 0 || policy.DiskQuotaMB <= 0 {
			continue
		}
		gone, _ := c.config.Sessions.PruneRecordings(meta.TeamID, time.Duration(policy.RetentionDays)*24*time.Hour, int64(policy.DiskQuotaMB)<<20)
		deleted = append(deleted, gone...)
	}
	c.ledger.mu.Lock()
	defer c.ledger.mu.Unlock()
	changed := len(deleted) > 0
	for _, meta := range deleted {
		c.ledger.Deleted[meta.ID] = meta.EndReason
	}
	for id := range c.ledger.Sessions {
		if _, err := c.config.Sessions.Snapshot(id); errors.Is(err, session.ErrSessionUnknown) {
			delete(c.ledger.Sessions, id)
			changed = true
		}
	}
	if changed {
		_ = c.ledger.save() // unsaved, a restart reports these as deleted for quota
	}
}
