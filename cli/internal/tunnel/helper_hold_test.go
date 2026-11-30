package tunnel

import (
	"bytes"
	"encoding/json"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"testing"
	"time"
)

func holdConn() *helperTerminalConn {
	return &helperTerminalConn{out: make(chan helperOutput, 256), done: make(chan struct{})}
}

// frame is output covering [start, start+len(text)).
func frame(start uint64, text string) helperOutput {
	return helperOutput{byteCursor: true, data: []byte(text), endSequence: start + uint64(len(text))}
}

func drain(c *helperTerminalConn) []helperOutput {
	var got []helperOutput
	for {
		select {
		case output := <-c.out:
			got = append(got, output)
		default:
			return got
		}
	}
}

func joined(outputs []helperOutput) string {
	var b bytes.Buffer
	for _, output := range outputs {
		b.Write(output.data)
	}
	return b.String()
}

// Not discarded (an idle prompt, a small backlog, a Ctrl-C that was data): everything held comes back byte for
// byte and in order: no repaint, nothing dropped.
func TestHoldReleasesUnchangedWhenNothingWasDiscarded(t *testing.T) {
	c := holdConn()
	c.startHold(7)
	for i, text := range []string{"aa", "bb", "cc"} {
		c.routeOutput(frame(uint64(i*2), text))
	}
	if got := drain(c); len(got) != 0 {
		t.Fatalf("%d outputs passed while the Ctrl-C was unanswered", len(got))
	}
	c.resolveHold(7, 6, false)
	if got := joined(drain(c)); got != "aabbcc" {
		t.Fatalf("released %q, want everything unchanged", got)
	}
	c.routeOutput(frame(6, "dd"))
	if got := joined(drain(c)); got != "dd" {
		t.Fatalf("after the hold %q passed, want dd", got)
	}
}

// Discarded: the screen passes at once and the held output up to the cut is dropped; output of the same stream
// is in sequence order, so what still arrives up to the cut after the answer is dropped, and the first output past it
// ends that.
func TestHoldDropsWhatTheHostDiscardedAndKeepsTheRest(t *testing.T) {
	c := holdConn()
	c.startHold(7)
	c.routeOutput(frame(0, "flood1"))
	c.routeOutput(helperOutput{checkpoint: true, data: []byte("SCREEN"), endSequence: 12})
	if got := joined(drain(c)); got != "SCREEN" {
		t.Fatalf("while held %q passed, want only the screen", got)
	}
	c.resolveHold(7, 12, true)
	if got := drain(c); len(got) != 0 {
		t.Fatalf("the discarded output was released: %q", joined(got))
	}
	c.routeOutput(frame(6, "flood2")) // still in flight when the answer came: ends at 12
	if got := drain(c); len(got) != 0 {
		t.Fatalf("a late frame up to the cut was painted: %q", joined(got))
	}
	c.routeOutput(frame(12, "after"))
	c.routeOutput(frame(17, "next"))
	if got := joined(drain(c)); got != "afternext" {
		t.Fatalf("after the cut %q passed, want afternext", got)
	}
}

// Output past the cut that was held when the answer came is kept (the shell's answer to the key).
func TestHoldKeepsOutputPastTheCutHeldBeforeTheAnswer(t *testing.T) {
	c := holdConn()
	c.startHold(7)
	c.routeOutput(frame(0, "flood"))
	c.routeOutput(frame(5, "prompt"))
	c.resolveHold(7, 5, true)
	if got := joined(drain(c)); got != "prompt" {
		t.Fatalf("released %q, want only the output past the cut", got)
	}
}

// A frame that straddles the cut keeps only its part after it.
func TestHoldTrimsAFrameAcrossTheCut(t *testing.T) {
	c := holdConn()
	c.startHold(7)
	c.routeOutput(frame(8, "01234567")) // [8,16)
	c.resolveHold(7, 12, true)
	if got := joined(drain(c)); got != "4567" {
		t.Fatalf("released %q, want the part after the cut", got)
	}
}

func TestHoldReleasesOnTimeout(t *testing.T) {
	previous := helperHoldTimeout
	helperHoldTimeout = 50 * time.Millisecond
	defer func() { helperHoldTimeout = previous }()
	c := holdConn()
	c.startHold(7)
	c.routeOutput(frame(0, "held"))
	time.Sleep(300 * time.Millisecond)
	if got := joined(drain(c)); got != "held" {
		t.Fatalf("after the timeout %q passed, want held", got)
	}
	c.routeOutput(frame(4, "live"))
	if got := joined(drain(c)); got != "live" {
		t.Fatalf("output is still held after the timeout: %q", got)
	}
}

func TestHoldReleasesWhenTheBufferIsFull(t *testing.T) {
	c := holdConn()
	c.startHold(7)
	big := bytes.Repeat([]byte("x"), helperHoldMaxBytes/2+1)
	c.routeOutput(helperOutput{byteCursor: true, data: big, endSequence: uint64(len(big))})
	if len(drain(c)) != 0 {
		t.Fatal("output passed before the buffer was full")
	}
	c.routeOutput(helperOutput{byteCursor: true, data: big, endSequence: 2 * uint64(len(big))})
	if got := drain(c); len(got) != 2 {
		t.Fatalf("%d outputs after overflow, want both released in order", len(got))
	}
}

func TestHoldIgnoresAnAnswerForAnotherKeyAndKeepsHoldingForTheNewest(t *testing.T) {
	c := holdConn()
	c.startHold(7)
	c.routeOutput(frame(0, "a"))
	c.startHold(9) // a second Ctrl-C supersedes the first; what was held stays held
	c.resolveHold(7, 1, true)
	if got := drain(c); len(got) != 0 {
		t.Fatal("an answer for the superseded key ended the hold")
	}
	c.resolveHold(9, 1, false)
	if got := joined(drain(c)); got != "a" {
		t.Fatalf("released %q, want a", got)
	}
}

func TestFlushHoldOnStreamEndReleasesTheHeldOutput(t *testing.T) {
	c := holdConn()
	c.startHold(7)
	c.routeOutput(frame(0, "tail"))
	c.flushHold()
	if got := joined(drain(c)); got != "tail" {
		t.Fatalf("released %q on stream end, want tail", got)
	}
}

// X-24: output already queued for Read when a discarded answer arrives (up to 16 MiB after a flood) is dropped too, not
// painted for as long as the flood took to print; the screen and what follows the cut are kept.
func TestHoldDropsOutputAlreadyQueuedForRead(t *testing.T) {
	c := holdConn()
	c.target = &resolver.TerminalTarget{}
	c.ackNotify = make(chan struct{}, 1)
	c.out <- frame(0, "flood1")
	c.out <- frame(6, "flood2")
	c.startHold(7)
	c.routeOutput(frame(12, "after")) // held, and past the cut: it ends the cut for arrivals, not for what is queued ahead of it
	c.resolveHold(7, 12, true)        // the cut is the end of flood2
	c.out <- helperOutput{checkpoint: true, data: []byte("SCREEN"), endSequence: 12}
	var got bytes.Buffer
	buf := make([]byte, 64)
	for got.Len() < len("afterSCREEN") {
		n, err := c.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		got.Write(buf[:n])
	}
	if got.String() != "afterSCREEN" {
		t.Fatalf("read %q, want the output after the cut and the screen only", got.String())
	}
}

// X-24: a discarded answer that arrives while Read is part-way through a chunk drops the rest of that chunk: on a slow
// console (Windows) one 256 KiB chunk is seconds of painting.
func TestHoldDropsTheRestOfAChunkReadHalfWay(t *testing.T) {
	c := holdConn()
	c.target = &resolver.TerminalTarget{}
	c.ackNotify = make(chan struct{}, 1)
	c.out <- frame(0, "floodflood")
	buf := make([]byte, 5)
	if n, err := c.Read(buf); err != nil || string(buf[:n]) != "flood" {
		t.Fatalf("first read %q, %v", buf[:n], err)
	}
	c.startHold(7)
	c.resolveHold(7, 10, true) // the cut is the end of the chunk
	c.out <- frame(10, "after")
	n, err := c.Read(buf)
	if err != nil || string(buf[:n]) != "after" {
		t.Fatalf("read %q, %v, want the output after the cut only", buf[:n], err)
	}
}

// The host publishes between the cut and the resync (the Ctrl-C waits there for a stuck paste), so output past the cut is
// held when the screen that covers it passes. Releasing it after that screen moved the cursor back: the local stream
// refused it (commitSequence) and the window's output stopped for good while its input worked (N6).
func TestHoldDropsHeldOutputTheScreenCovers(t *testing.T) {
	c := holdConn()
	c.target = &resolver.TerminalTarget{}
	c.ackNotify = make(chan struct{}, 1)
	c.startHold(7)
	c.routeOutput(frame(0, "flood1"))
	c.routeOutput(frame(6, "flood2"))
	c.routeOutput(helperOutput{checkpoint: true, data: []byte("SCREEN"), endSequence: 12})
	c.routeOutput(frame(12, "prompt"))
	c.resolveHold(7, 8, true)
	c.routeOutput(frame(18, "answer"))
	if got := joined(drain(c)); got != "SCREENpromptanswer" {
		t.Fatalf("painted %q, want the screen and what follows it", got)
	}
}

// X-24: Ctrl-C must not wait for the terminal. With a slow terminal the read loop sits handing a chunk to Read; the hold took the
// lock the read loop kept there, so the key left only when the terminal had painted its current chunk (CI: 0.9 s of a 1 s budget;
// never on a paused terminal). The host's answer, and a screen that overtakes it, must be read while the terminal takes nothing.
func TestCtrlCIsSentAndAnsweredWhileTheTerminalTakesNothing(t *testing.T) {
	for _, screenFirst := range []bool{false, true} {
		message := newExecMessageConnection()
		c := newHelperTerminalConn(message, &resolver.TerminalTarget{}, 1)
		c.streamID = 4
		t.Cleanup(func() { c.finish(0, nil); _ = message.Close() })
		go c.writeLoop()
		go c.readLoop()
		output := func(channel byte, start uint64, data string) {
			encoded, err := protocol.EncodeTerminalOutput(protocol.TerminalOutputFrame{Channel: channel, StreamID: 4, StartSequence: start, Data: []byte(data)}, nil)
			if err != nil {
				t.Fatal(err)
			}
			message.reads <- execMessage{kind: helperBinaryMessage, data: encoded}
		}
		output(protocol.TerminalStdout, 0, "one") // fills the queue for Read
		output(protocol.TerminalStdout, 3, "two") // the read loop waits for Read with this one
		for deadline := time.Now().Add(time.Second); len(message.reads) != 0 || len(c.out) != 1; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the read loop did not take the output")
			}
		}
		time.Sleep(50 * time.Millisecond)
		go func() { _, _ = c.Write([]byte{0x03}) }()
		select {
		case written := <-message.writes:
			if written.kind != helperBinaryMessage || written.data[len(written.data)-1] != 0x03 {
				t.Fatalf("sent %v %q, want the Ctrl-C", written.kind, written.data)
			}
		case <-time.After(time.Second):
			t.Fatal("Ctrl-C was not sent while the terminal took no output")
		}
		if screenFirst {
			output(protocol.TerminalScreenCheckpoint, 6, "\x01SCREEN")
		}
		payload, err := json.Marshal(map[string]any{"event": "terminal_input_result", "stream_id": 4, "sequence": 1, "status": "accepted", "interrupt_through": 6, "interrupt_discarded": true})
		if err != nil {
			t.Fatal(err)
		}
		event, err := json.Marshal(helperFrame{Type: "event", RequestID: "input_4_1", Version: helperProtocolVersion, Payload: payload})
		if err != nil {
			t.Fatal(err)
		}
		message.reads <- execMessage{kind: helperStructuredMessage, data: event}
		for deadline := time.Now().Add(time.Second); c.hold.readDrop.Load() != 6; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("screen first %v: the host's answer was not read while the terminal took no output", screenFirst)
			}
		}
		output(protocol.TerminalStdout, 6, "prompt")
		want := "prompt"
		if screenFirst {
			want = "SCREENprompt"
		}
		painted := make(chan string, 1)
		go func() {
			var got bytes.Buffer
			buffer := make([]byte, 64)
			for got.Len() < len(want) {
				n, err := c.Read(buffer)
				got.Write(buffer[:n])
				if err != nil {
					break
				}
			}
			painted <- got.String()
		}()
		select {
		case got := <-painted:
			if got != want {
				t.Fatalf("screen first %v: painted %q, want %q", screenFirst, got, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("screen first %v: the output after the cut did not arrive", screenFirst)
		}
	}
}

// A second Ctrl-C while a release waits for the terminal takes what is not painted yet back into its hold, in order.
func TestCtrlCDuringAReleaseTakesTheRestBackIntoTheHold(t *testing.T) {
	c := &helperTerminalConn{out: make(chan helperOutput), done: make(chan struct{})}
	c.startHold(7)
	c.routeOutput(frame(0, "aa"))
	c.routeOutput(frame(2, "bb"))
	released := make(chan struct{})
	go func() { defer close(released); c.resolveHold(7, 0, false) }()
	if got := <-c.out; string(got.data) != "aa" {
		t.Fatalf("released %q first, want aa", got.data)
	}
	started := make(chan struct{})
	go func() { defer close(started); c.startHold(9) }()
	for _, signal := range []chan struct{}{started, released} {
		select {
		case <-signal:
		case <-time.After(time.Second):
			t.Fatal("a Ctrl-C waited for the terminal to take the released output")
		}
	}
	c.routeOutput(frame(4, "cc"))
	c.out = make(chan helperOutput, 8)
	c.resolveHold(9, 0, false)
	if got := joined(drain(c)); got != "bbcc" {
		t.Fatalf("released %q after the second answer, want bbcc", got)
	}
}

// A second Ctrl-C does not bring back what the host discarded for the first one: it is still queued for Read (a slow terminal
// has not got to it) or in flight when the second key leaves, which no longer waits for the terminal.
func TestSecondCtrlCKeepsTheFirstCut(t *testing.T) {
	c := holdConn()
	c.target = &resolver.TerminalTarget{}
	c.ackNotify = make(chan struct{}, 1)
	c.out <- frame(0, "flood1")
	c.startHold(7)
	c.resolveHold(7, 12, true)
	c.startHold(9)
	c.routeOutput(frame(6, "flood2")) // in flight at the first cut
	c.resolveHold(9, 12, false)
	c.routeOutput(frame(12, "after"))
	buf := make([]byte, 64)
	n, err := c.Read(buf)
	if err != nil || string(buf[:n]) != "after" {
		t.Fatalf("read %q, %v, want only the output after the first cut", buf[:n], err)
	}
}
