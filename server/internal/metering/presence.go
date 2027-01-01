package metering

import (
	"context"
	"crypto/rand"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
)

const (
	// PresenceFlushEvery is how long a wait's presence may sit in memory before it is written: one statement for all the
	// machines that came in it.
	PresenceFlushEvery = time.Second
	// presenceQuiet is how long after its last wait began a machine is let go. A wait is held machineevents.MaxWait, and
	// the next one follows at once, or after a client's first reconnect; it is under the offline cutoff, which counts from
	// that last wait (TestAMachineIsLetGoBetweenAWaitAndTheOfflineCutoff).
	presenceQuiet = 75 * time.Second
	// presenceBeat is how often the process says that it is there. Its machines go offline when it has not for the
	// offline cutoff.
	presenceBeat = 10 * time.Second
)

// Phones are in the same set by the session id of their sign-in, which no machine id matches: their account wait is
// their presence. The claim publishes to the account's lists when the phone was offline.
const (
	claimPhones = `WITH due AS (SELECT id,user_id,presence_server IS NULL AND seen_at IS NULL AS came FROM phones
 WHERE session_id=ANY($1::text[]) AND presence_server IS DISTINCT FROM $2 ORDER BY id FOR UPDATE),
 claimed AS (UPDATE phones SET presence_server=$2,seen_at=NULL FROM due WHERE phones.id=due.id)
 SELECT paperboat.publish_account_topic(array_agg(DISTINCT user_id),'inventory') FROM due WHERE came HAVING count(*)>0`
	releasePhones = `UPDATE phones p SET presence_server=NULL,seen_at=now()-make_interval(secs=>quiet.seconds)
 FROM (SELECT unnest($1::text[]) AS id, unnest($3::float8[]) AS seconds) quiet WHERE p.session_id=quiet.id AND p.presence_server=$2`
)

// presence is the machines whose events waits this process holds. The database knows which process vouches for a machine
// (user_machines.presence_server) and is written when that changes, not while a machine stays.
type presence struct {
	mu       sync.Mutex
	server   string // this process
	beatAt   time.Time
	lost     *machineevents.Journal
	machines map[string]*waitingMachine
}

type waitingMachine struct {
	seen time.Time // when its last wait began
	held bool      // the database has it under this process
	due  bool      // it must be claimed
}

// TouchMachinePresence records that a machine-events wait of machineID began. FlushPresence writes what follows from it.
func (r *RuntimeRepository) TouchMachinePresence(_ context.Context, machineID string) error {
	p := &r.presence
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.machines == nil {
		p.machines = map[string]*waitingMachine{}
	}
	m := p.machines[machineID]
	if m == nil {
		m = &waitingMachine{}
		p.machines[machineID] = m
	}
	m.seen, m.due = time.Now(), !m.held
	return nil
}

// ForgetPresence drops a claim not yet written: its phone said goodbye.
func (r *RuntimeRepository) ForgetPresence(id string) {
	p := &r.presence
	p.mu.Lock()
	defer p.mu.Unlock()
	if m := p.machines[id]; m != nil {
		m.due = false
	}
}

// FlushPresence claims the machines whose waits came to this process and lets go of those that went quiet. A crash loses
// nothing: the process stops saying that it is there, and its machines were last seen when it last did.
func (r *RuntimeRepository) FlushPresence(ctx context.Context) error {
	p := &r.presence
	if p.server == "" {
		p.server = rand.Text()
		if r.Events != nil {
			p.lost = r.Events.NewJournal("presence-lost:" + p.server + ":")
		}
	}
	// Before any claim: a machine must never be under a process nobody knows.
	if time.Since(p.beatAt) >= presenceBeat {
		if err := r.db.Queries().BeatPresenceServer(ctx, p.server); err != nil {
			return err
		}
		p.beatAt = time.Now()
	}
	due, quiet := p.take(time.Now())
	if len(due) > 0 {
		answered, err := r.db.Queries().ClaimUserMachinesPresence(ctx, dbsqlc.ClaimUserMachinesPresenceParams{Ids: due, Server: p.server})
		if err != nil {
			return err
		}
		if _, err := r.db.SQL().ExecContext(ctx, claimPhones, due, p.server); err != nil {
			return err
		}
		p.claimed(due, answered)
	}
	if len(quiet) == 0 {
		return nil
	}
	ids, seconds := make([]string, 0, len(quiet)), make([]float64, 0, len(quiet))
	for id, seen := range quiet {
		ids, seconds = append(ids, id), append(seconds, time.Since(seen).Seconds())
	}
	kept, err := r.db.Queries().ReleaseUserMachinesPresence(ctx, dbsqlc.ReleaseUserMachinesPresenceParams{Ids: ids, Server: p.server, QuietSeconds: seconds})
	if err != nil {
		return err
	}
	if _, err := r.db.SQL().ExecContext(ctx, releasePhones, ids, p.server, seconds); err != nil {
		return err
	}
	for _, id := range kept {
		delete(quiet, id) // the next flush tries again
	}
	p.released(quiet)
	return nil
}

// take returns the machines to claim and, with their last wait, those to let go. A quiet one is let go whether or not it
// is thought held: the database decides.
func (p *presence) take(now time.Time) (due []string, quiet map[string]time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lost != nil {
		names, complete := p.lost.Take()
		for _, id := range names {
			if m := p.machines[id]; m != nil {
				m.held = false
			}
		}
		if !complete {
			for _, m := range p.machines {
				m.held = false
			}
		}
	}
	quiet = map[string]time.Time{}
	for id, m := range p.machines {
		switch {
		case now.Sub(m.seen) >= presenceQuiet:
			quiet[id] = m.seen
		case m.due:
			due = append(due, id)
		}
	}
	return due, quiet
}

// claimed records the answer to a claim. A machine that is not online is not in it and is asked for again at its next
// wait; one whose row another transaction held is asked for again at the next flush.
func (p *presence) claimed(due []string, answered []dbsqlc.ClaimUserMachinesPresenceRow) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, id := range due {
		p.machines[id].due = false
	}
	for _, a := range answered {
		m := p.machines[a.ID]
		m.held, m.due = a.Held && p.lost != nil, !a.Held
	}
}

func (p *presence) released(quiet map[string]time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, seen := range quiet {
		if m := p.machines[id]; m.seen.Equal(seen) {
			delete(p.machines, id)
		} else { // it came back while it was let go
			m.held, m.due = false, true
		}
	}
}
