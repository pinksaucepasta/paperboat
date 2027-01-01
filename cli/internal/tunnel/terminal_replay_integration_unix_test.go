//go:build darwin || linux

package tunnel

import (
	"sync/atomic"
	"testing"
)

func TestNativeTerminalReattachRestoresCoherentScreenWithoutReplayingInput(t *testing.T) {
	host, authorizer, sessions, target := terminalReplayHost(t)
	var committed atomic.Int64
	target.SequenceSink = func(sequence int) { committed.Store(int64(sequence)) }
	attach := func() *helperTerminalConn {
		return attachReplayTerminal(t, host, authorizer, &target, newExecCanaryWire())
	}
	first := attach()
	if _, err := first.Write([]byte("stty -echo; PB_OWNED=retained; printf 'PB_FIRST_%s\\n' \"$PB_OWNED\"\n")); err != nil {
		t.Fatal(err)
	}
	terminalReadUntil(t, first, []byte("PB_FIRST_retained"))
	before, err := sessions.Snapshot(target.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	target.AfterSequence = 0
	second := attach()
	terminalReadUntil(t, second, []byte("PB_FIRST_retained"))
	if _, err := second.Write([]byte("printf 'PB_SECOND_%s\\n' \"$PB_OWNED\"\n")); err != nil {
		t.Fatal(err)
	}
	terminalReadUntil(t, second, []byte("PB_SECOND_retained"))
	after, err := sessions.Snapshot(target.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Generation != before.Generation {
		t.Fatal("reattach restarted the shell")
	}
	if uint64(committed.Load()) > after.LatestSequence {
		t.Fatal("screen byte length advanced the output cursor")
	}
}
