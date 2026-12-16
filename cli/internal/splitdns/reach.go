package splitdns

import (
	"context"
	"net"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// reachTTL is how long a result is reused; reachBound is the longest a machine page waits for its machine (a var so
// the test of the bound need not wait it out).
const reachTTL = 10 * time.Second

var reachBound = 4 * time.Second

// machineReach is one reachability check of a machine over the proxy's own dialer (the path its ports use).
type machineReach struct {
	OK    bool
	Path  string // direct, peer_relay, regional_relay or unknown; set when OK and the dial knows it
	Cause errorreport.ReachCause
}

type reachEntry struct {
	done chan struct{} // closed once res and at are set
	res  machineReach
	at   time.Time
}

// reachCache runs one check per machine at a time and keeps its result for reachTTL.
type reachCache struct {
	mu      sync.Mutex
	entries map[string]*reachEntry // by machine ID: bounded by the machines the proxy routes
}

// check returns the machine's reachability: a fresh result of the last reachTTL, the check already running, or a
// new one dialing address (with ctx naming the machine, as the proxy's own dials do). fresh skips the kept result.
// It returns by reachBound however the dialer behaves.
func (c *reachCache) check(ctx context.Context, machineID, address string, fresh bool, dial func(context.Context, string, string) (net.Conn, error)) machineReach {
	c.mu.Lock()
	e := c.entries[machineID]
	if e != nil {
		select {
		case <-e.done:
			if fresh || time.Since(e.at) >= reachTTL {
				e = nil
			}
		default: // in flight: join it
		}
	}
	if e == nil {
		e = &reachEntry{done: make(chan struct{})}
		if c.entries == nil {
			c.entries = map[string]*reachEntry{}
		}
		c.entries[machineID] = e
		go e.run(machineID, address, dial)
	}
	c.mu.Unlock()
	select {
	case <-e.done:
		return e.res
	case <-ctx.Done():
		return machineReach{Cause: errorreport.ReachTimeout}
	}
}

// run dials once, ends at reachBound even if dial ignores its context, and closes a connection that arrives late.
func (e *reachEntry) run(machineID, address string, dial func(context.Context, string, string) (net.Conn, error)) {
	ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), routeMachineKey{}, machineID), reachBound)
	defer cancel()
	type dialed struct {
		conn net.Conn
		err  error
	}
	ch := make(chan dialed, 1)
	go func() {
		conn, err := dial(ctx, "tcp", address)
		ch <- dialed{conn, err}
	}()
	select {
	case d := <-ch:
		e.res = reachOf(d.conn, d.err)
	case <-ctx.Done():
		e.res = machineReach{Cause: errorreport.ReachTimeout}
		go func() {
			if d := <-ch; d.conn != nil {
				_ = d.conn.Close()
			}
		}()
	}
	e.at = time.Now()
	close(e.done)
}

// reachOf reads a dial: the connection's own Path when it has one, and for a failure whether the dial got to the
// machine (only its service failed) or the typed reason it did not.
func reachOf(conn net.Conn, err error) machineReach {
	if err != nil {
		if reached, cause := errorreport.MachineReach(err); !reached {
			return machineReach{Cause: cause}
		}
		return machineReach{OK: true}
	}
	defer func() { _ = conn.Close() }()
	if p, ok := conn.(interface{ Path() string }); ok {
		return machineReach{OK: true, Path: p.Path()}
	}
	return machineReach{OK: true}
}

// pageReach words a check for the machine page; it is the one place the causes get their sentences.
func (r machineReach) page() *pageReach {
	if r.OK {
		switch r.Path {
		case "direct":
			return &pageReach{OK: true, Text: "Connected directly."}
		case "peer_relay", "regional_relay":
			return &pageReach{OK: true, Text: "Connected through a relay."}
		}
		return &pageReach{OK: true, Text: "Connected."}
	}
	text := "Paperboat could not connect to the machine. Check that it is online."
	switch r.Cause {
	case errorreport.ReachGrantRefused:
		text = "The access grant for this machine was refused. Check that it is still shared with your account."
	case errorreport.ReachNotInNetwork:
		text = "This machine isn't in your private network. Check that it belongs to your account or team."
	case errorreport.ReachNoPath:
		text = "There is no direct or relay path to the machine. Check that it is online."
	case errorreport.ReachTimeout:
		text = "The connection timed out. Check that the machine is online."
	}
	return &pageReach{Text: text}
}
