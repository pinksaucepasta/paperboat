package errorreport

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/quicend"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// LinkLoss says how a terminal's link ended while its terminal went on.
type LinkLoss struct {
	Reason   string        // one word: LinkEndReason's, or why this side gave the link up
	Path     string        // "direct", "relay", ...; "" when unknown
	Up       time.Duration // how long the link was attached
	Silent   time.Duration // since the other side was last heard; negative when unknown
	App      string        // "foreground" or "background" in the app; "" in pb
	Expected bool          // a cause that one new link clears: recorded from the second in a row
}

// linkHeld is how long a link stays up to end its terminal's streak of losses.
const linkHeld = 30 * time.Second

var linkLosses reporting.Streaks

// CaptureLinkLoss records one lost link. key is the machine or session, which stays in this process. Each loss goes to
// the local record (the problem report); a streak sends one event per reason. The facts travel as fixed words in the
// error chain, which a person's own server takes too.
func (r *Reporter) CaptureLinkLoss(ctx context.Context, key string, loss LinkLoss, err error) {
	ctx = r.ambient(ctx)
	f := ProjectFault(ctx, (&Streak{}).component(r), "terminal", "delivery", "terminal_session_failed", err)
	if f.Code == "" {
		return
	}
	if loss.Up >= linkHeld {
		linkLosses.Recover(key)
	}
	streak := linkLosses.Fail(key, loss.Reason, loss.Expected, true)
	cause := f.ErrorType
	if n := len(f.ErrorChain); n > 0 {
		cause = f.ErrorChain[n-1] // what the wrappers hold
	}
	chain := []string{cause, "path_" + loss.Path, fmt.Sprintf("up_%ds", loss.Up/time.Second)}
	if loss.Path == "" {
		chain[1] = "path_unknown"
	}
	if loss.Silent >= 0 {
		chain = append(chain, fmt.Sprintf("silent_%ds", loss.Silent/time.Second))
	}
	chain = append(chain, fmt.Sprintf("row_%d", streak.Failures))
	if loss.App != "" {
		chain = append(chain, loss.App)
	}
	f.ErrorType, f.ErrorChain = loss.Reason, chain
	f.ErrorMessage = ""                                               // a network error's text names addresses
	f.Outcome, f.Severity, f.PeerResetOnly = "failed", "error", false // a peer's reset is what this record is about
	r.captureFault(ctx, f, streak.Raise, true)
}

// LinkEndReason names why the other side or the network ended a link.
func LinkEndReason(err error) string {
	var refused interface{ LinkEndReason() string }
	if errors.As(err, &refused) {
		return refused.LinkEndReason()
	}
	failure, failed := quicend.Classify(err)
	if !failed {
		return "goodbye"
	}
	switch failure.Reason {
	case "idle_timeout", "timeout":
		return "no_reply"
	case "stateless_reset":
		return "other_process"
	case "connection_lost":
		return "ended_by_peer"
	case "stream_reset", "connection_reset", "broken_pipe":
		return "reset"
	case "peer_closed_with_error":
		return "refused"
	}
	return failure.Reason
}
