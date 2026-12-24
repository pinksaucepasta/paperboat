// Package maintenance is maintenance mode on the server: nothing works for users until an operator ends it, and every
// answer says why. The switch is one row; every server hears a change at once (NOTIFY), reads it again every PollEvery
// while it cannot listen, and answers from memory. A server whose database is gone is switched on by a file on its own machine instead: it is in
// maintenance when the row or its own file says so.
//
// Prior art: GitLab's maintenance mode (503 with Retry-After, its own text), Immich's maintenance program (a command on
// the machine, a small server that needs no database).
package maintenance

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	shared "github.com/pinksaucepasta/paperboat/shared/maintenance"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	channel = "paperboat_maintenance"
	// PollEvery bounds how long a missed notification or a new file goes unnoticed.
	PollEvery = 5 * time.Second
	readLimit = 2 * time.Second
	// SettleAfter is how long after the end nothing is marked as gone: every computer, edge and relay needs time to report.
	SettleAfter = 10 * time.Minute
)

// row is the stored switch.
type row struct {
	on       bool
	notice   shared.Notice
	since    time.Time
	by       string
	endedAgo *time.Duration // by the database's clock; nil: it never ended
}

// State is what this server knows. Its zero value and nil are "off".
type State struct {
	db     *db.DB
	dir    string
	logger *slog.Logger

	// reading orders the reads: an older answer never overwrites a newer one.
	reading sync.Mutex
	mu      sync.Mutex
	row     row
	file    *File
	endedAt time.Time // by this server's clock
	// fileEnded: the file is gone and the row does not know yet when that was.
	fileEnded bool
	serving   context.Context // ends when maintenance goes on
	stop      context.CancelFunc
	changed   chan struct{} // closed on every change
	listening bool          // a notification comes for every change of the row
	others    map[string]func()
	conn      *pgx.Conn // the listening connection, kept between sessions; only the listener uses it
}

// Also calls heard for every notification on another channel, and when notifications may have been missed: one connection of each
// server listens for all of them. Call it before the listener starts.
func (s *State) Also(channel string, heard func()) {
	if s.others == nil {
		s.others = map[string]func(){}
	}
	s.others[channel] = heard
}

// New makes the state of a server whose own file lies in stateDirectory (empty: it can have none).
func New(store *db.DB, stateDirectory string, logger *slog.Logger) *State {
	s := &State{db: store, dir: stateDirectory, logger: logger, changed: make(chan struct{})}
	s.serving, s.stop = context.WithCancel(context.Background())
	return s
}

// On reports whether this server refuses requests, with what it says.
func (s *State) On() (shared.Notice, bool) {
	if s == nil {
		return shared.Notice{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.row.on:
		return s.row.notice, true
	case s.file != nil:
		return s.file.Notice, true
	}
	return shared.Notice{}, false
}

// Mark is what this server's row in the list of servers says: "", "switch" or "file". A file is named even when the
// switch is on too, because only its own machine can end it.
func (s *State) Mark() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.file != nil:
		return "file"
	case s.row.on:
		return "switch"
	}
	return ""
}

// Changed closes at the next change.
func (s *State) Changed() <-chan struct{} {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

// Serving returns ctx, ended also when maintenance goes on. The returned function must be called.
func (s *State) Serving(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	if s == nil {
		return ctx, cancel
	}
	s.mu.Lock()
	serving := s.serving
	s.mu.Unlock()
	unhook := context.AfterFunc(serving, cancel)
	return ctx, func() { unhook(); cancel() }
}

// apply takes in what was read. A nil argument was not read: what is known of it stays.
func (s *State) apply(r *row, file *File, fileRead bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.row.on || s.file != nil
	before, beforeFile := s.row, s.file
	if r != nil {
		s.row = *r
		// The latest end counts: the row may still name an older one than the end of this machine's own file.
		if r.endedAgo != nil {
			if at := time.Now().Add(-*r.endedAgo); at.After(s.endedAt) {
				s.endedAt = at
			}
		}
	}
	if fileRead {
		s.file = file
	}
	is := s.row.on || s.file != nil
	switch {
	case is && !was:
		s.stop()
		s.fileEnded = false // an end nobody stored yet is none any more
		s.logger.Warn("maintenance is on: every request is refused and background work stops", "by_file", s.file != nil)
	case was && !is:
		s.serving, s.stop = context.WithCancel(context.Background())
		s.endedAt = time.Now()
		s.fileEnded = beforeFile != nil
		s.logger.Info("maintenance ended")
	}
	if is != was || s.row.on != before.on || (s.file == nil) != (beforeFile == nil) {
		close(s.changed)
		s.changed = make(chan struct{})
	}
}

// Refresh reads the row and the file. A row that cannot be read changes nothing: the server goes on with what it knows.
func (s *State) Refresh(ctx context.Context) error {
	return s.refresh(ctx, true)
}

func (s *State) refresh(ctx context.Context, readsRow bool) error {
	s.reading.Lock()
	defer s.reading.Unlock()
	file, fileErr := ReadFile(s.dir)
	if fileErr != nil {
		// It is there and cannot be read: somebody wants maintenance.
		s.logger.Error("the maintenance file cannot be read; maintenance is on without its text", "error", fileErr)
		file = &File{}
	}
	s.apply(nil, file, true)
	if !readsRow {
		return s.recordFileEnd(ctx)
	}
	r, err := readRow(ctx, s.db)
	if err != nil {
		return err
	}
	s.apply(&r, nil, false)
	return s.recordFileEnd(ctx)
}

// poll is Refresh for the loops: a database that hangs must not keep the file from being read.
func (s *State) poll(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()
	return s.Refresh(ctx)
}

// recordFileEnd stores when a file's maintenance ended, for the servers and workers that did not see it.
func (s *State) recordFileEnd(ctx context.Context) error {
	s.mu.Lock()
	due := s.fileEnded
	s.mu.Unlock()
	if !due {
		return nil
	}
	if err := StoreEnd(ctx, s.db); err != nil {
		return err
	}
	s.mu.Lock()
	s.fileEnded = false
	s.mu.Unlock()
	return nil
}

// ListenFor runs one LISTEN session of at most d. The connection stays for the next session, so nothing is lost in between
// (machineevents.Hub does the same). A new connection reads the switch and calls everybody of Also: what was said before is unknown.
func (s *State) ListenFor(ctx context.Context, d time.Duration) error {
	session, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	err := s.listen(session)
	if ctx.Err() != nil && s.conn != nil {
		s.hangUp() // no session follows
	}
	if session.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (s *State) listen(ctx context.Context) error {
	if s.conn != nil {
		// A connection that died without a word would stay silent for as long as TCP keepalive allows: ask once a session.
		check, cancel := context.WithTimeout(ctx, readLimit)
		err := s.conn.Ping(check)
		cancel()
		if err != nil {
			s.hangUp()
		}
	}
	if s.conn == nil {
		pooled, err := s.db.Direct().Acquire(ctx)
		if err != nil {
			return fmt.Errorf("maintenance listener: acquire: %w", err)
		}
		s.conn = pooled.Hijack() // it outlives a session and must not hold up the pool's Close
		for _, name := range append(slices.Collect(maps.Keys(s.others)), channel) {
			if _, err = s.conn.Exec(ctx, "LISTEN "+name); err != nil {
				s.hangUp()
				return fmt.Errorf("maintenance listener: listen: %w", err)
			}
		}
		if err = s.poll(ctx); err != nil {
			s.hangUp()
			return err
		}
		for _, heard := range s.others {
			heard()
		}
		s.told(true)
	}
	for {
		notification, err := s.conn.WaitForNotification(ctx)
		if err != nil {
			if s.conn.IsClosed() || !errors.Is(err, context.DeadlineExceeded) {
				s.hangUp()
			}
			return fmt.Errorf("maintenance listener: wait: %w", err)
		}
		if heard := s.others[notification.Channel]; heard != nil {
			heard()
		} else if err = s.poll(ctx); err != nil {
			s.hangUp()
			return err
		}
	}
}

// hangUp closes the listening connection; the next session makes a new one.
func (s *State) hangUp() {
	s.told(false)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = s.conn.Close(ctx)
	s.conn = nil
}

func (s *State) told(listening bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listening = listening
}

func readRow(ctx context.Context, store *db.DB) (row, error) {
	var r row
	var ago *float64
	err := store.Pool().QueryRow(ctx, `SELECT m.enabled,m.body,m.expected_end,m.since,coalesce(o.email,nullif(m.host,''),''),extract(epoch FROM now()-m.ended_at)::float8
 FROM paperboat.maintenance m LEFT JOIN paperboat.operator_accounts o ON o.id=m.operator_id`).Scan(&r.on, &r.notice.Text, &r.notice.ExpectedEnd, &r.since, &r.by, &ago)
	if errors.Is(err, pgx.ErrNoRows) {
		return row{}, nil
	}
	if err != nil {
		return row{}, fmt.Errorf("read maintenance: %w", err)
	}
	if ago != nil {
		d := time.Duration(*ago * float64(time.Second))
		r.endedAgo = &d
	}
	return r, nil
}

// Work says when background work may run.
type Work int

const (
	// Stops is every kind of work nobody listed otherwise: it stops while maintenance is on.
	Stops Work = iota
	// Settles marks things as gone (computers offline, tunnels expired, nodes silent): it also waits SettleAfter afterwards.
	Settles
	// Runs is what a server needs to come back: it never stops.
	Runs
)

// Hold runs worker only while its kind of work may run. It is stopped when maintenance goes on and started again
// afterwards; held hears both.
func (s *State) Hold(work Work, worker func(context.Context) error, held func(bool)) func(context.Context) error {
	if s == nil || work == Runs {
		return worker
	}
	return func(ctx context.Context) error {
		for {
			if err := s.wait(ctx, work, held); err != nil {
				return err
			}
			run, cancel := s.Serving(ctx)
			err := worker(run)
			stopped := run.Err() != nil && ctx.Err() == nil
			cancel()
			if !stopped {
				return err
			}
		}
	}
}

// Settling reports whether maintenance is on or ended less than SettleAfter ago: what is silent now is not gone.
func (s *State) Settling() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.row.on || s.file != nil || !s.endedAt.IsZero() && time.Since(s.endedAt) < SettleAfter
}

func (s *State) wait(ctx context.Context, work Work, held func(bool)) error {
	told := false
	for {
		s.mu.Lock()
		on, changed := s.row.on || s.file != nil, s.changed
		var left time.Duration
		if work == Settles && !s.endedAt.IsZero() {
			left = time.Until(s.endedAt.Add(SettleAfter))
		}
		s.mu.Unlock()
		if !on && left <= 0 {
			if told {
				held(false)
			}
			return nil
		}
		if !told {
			told = true
			held(true)
		}
		var timer <-chan time.Time
		if !on {
			timer = time.After(left)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		case <-timer:
		}
	}
}

// Watch reads the file every PollEvery until ctx ends, and the switch too while no listener is told of its changes.
func (s *State) Watch(ctx context.Context) {
	defer safego.Report()
	if s == nil {
		return
	}
	ticker := time.NewTicker(PollEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.mu.Lock()
			told := s.listening && !s.fileEnded // the end of this machine's own file is still to be stored
			s.mu.Unlock()
			if told {
				bounded, cancel := context.WithTimeout(ctx, readLimit) // it may store the end of the file
				_ = s.refresh(bounded, false)
				cancel()
				continue
			}
			_ = s.poll(ctx) // the listener reports a database that does not answer
		}
	}
}
