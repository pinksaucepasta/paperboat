package tunnel

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

// Output made while the terminal was away can be more than the host replays. The host then sends its screen, and keeps the
// output itself in its history: Read puts that in the screen's place, or the mark before the screen when it cannot be had.
const (
	missedOutputMax  = protocol.TerminalHistoryPageMax
	missedOutputWait = 5 * time.Second
)

// outputGap is what the host no longer replays, until Read has met the screen that ends it.
type outputGap struct {
	helperReplayGapDetails
	modes  string // the terminal's modes behind the gap
	screen []helperOutput
}

// closeGap takes one output from the read loop and returns what Read shows for it.
func (c *helperTerminalConn) closeGap(output helperOutput) (shown []helperOutput) {
	gap := c.gap
	if output.checkpoint {
		gap.screen = append(gap.screen, output)
		if output.endSequence == 0 {
			return nil // more of the screen follows
		}
	}
	c.gap = nil
	if output.checkpoint {
		missed, held, err := c.missedOutput(gap.RequestedSequence, output.endSequence)
		if err == nil {
			return append(missed, held...)
		}
		defer func() { shown = append(shown, held...) }()
		diagnosticlog.TryInfo("missed terminal output not loaded", "bytes", output.endSequence-gap.RequestedSequence, "reason", err.Error())
	} else {
		gap.screen = append(gap.screen, output)
	}
	return append([]helperOutput{{data: []byte(terminalprotocol.ReplayGapMarker), endSequence: gap.LatestSequence}, {data: []byte(terminalModesOff + gap.modes)}}, gap.screen...)
}

// missedOutput fetches the missed output. The answer comes behind the program's live output on the same link, so
// that is taken meanwhile and returned as held, up to helperHoldMaxBytes.
func (c *helperTerminalConn) missedOutput(from, to uint64) (missed, held []helperOutput, err error) {
	fetched := make(chan struct{})
	go func() {
		defer safego.Report()
		defer close(fetched)
		missed, err = c.fetchOutput(from, to)
	}()
	for live, size := c.out, 0; ; {
		next := live
		if size >= helperHoldMaxBytes {
			next = nil
		}
		select {
		case <-fetched:
			return missed, held, err
		case output, ok := <-next:
			if !ok {
				live = nil
				continue
			}
			held, size = append(held, output), size+len(output.data)
		}
	}
}

// fetchOutput is the session's output [from, to) out of the host's history, whole or not at all.
func (c *helperTerminalConn) fetchOutput(from, to uint64) ([]helperOutput, error) {
	if to < from || to-from > missedOutputMax {
		return nil, errors.New("more output was missed than is loaded")
	}
	ctx, cancel := context.WithTimeout(context.Background(), missedOutputWait)
	defer cancel()
	var missed []helperOutput
	for before := uint64(0); ; {
		page, err := c.History(ctx, before)
		if err != nil {
			return nil, err
		}
		for _, chunk := range slices.Backward(page.Chunks) {
			start, end := max(chunk.Start, from), min(chunk.End, to)
			if start < end {
				missed = append(missed, helperOutput{byteCursor: true, data: chunk.Data[start-chunk.Start : end-chunk.Start], endSequence: end})
			}
			if chunk.Start <= from {
				slices.Reverse(missed)
				return missed, nil
			}
		}
		if page.NextBefore == 0 || before != 0 && page.NextBefore >= before {
			return nil, errors.New("the machine no longer has the missed output")
		}
		before = page.NextBefore
	}
}
