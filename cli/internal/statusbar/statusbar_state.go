package statusbar

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi/parser"
)

func (b *Bar) SetIdentity(computer, terminal string) {
	b.mu.Lock()
	b.computer = safeLabel(computer)
	b.terminal = safeLabel(terminal)
	b.updateTitleLocked()
	b.drawLocked()
	b.mu.Unlock()
}

// SetViewportChanged installs the live PTY resize callback after the remote
// connection has been established.
func (b *Bar) SetViewportChanged(callback func(cols, rows uint16)) {
	b.mu.Lock()
	b.viewportChanged = callback
	b.mu.Unlock()
}

func (b *Bar) updateTitleLocked() {
	if !b.terminalTitle || b.closed {
		return
	}
	if !b.titlePushed {
		_, _ = fmt.Fprint(b.serializedOut, "\x1b[22;0t")
		b.titlePushed = true
	}
	computer, terminal, _ := b.identityLocked()
	mark := ""
	if b.recording {
		mark = "● REC · "
	}
	_, _ = fmt.Fprintf(b.serializedOut, "\x1b]0;%sPaperboat - %s / %s\x07", mark, computer, terminal)
}

func (b *Bar) restoreTitleLocked() {
	if b.titlePushed {
		_, _ = fmt.Fprint(b.serializedOut, "\x1b[23;0t")
		b.titlePushed = false
	}
}

// SetConnection shows the state of the link. A link that stopped answering takes the bar's row back from a full-screen
// application, or a person typing into one would see nothing at all. Once connected the row goes back to the application,
// unless REC or the settings keep the bar there: released says so, and the caller has the application draw it again. The
// remote size is the caller's to send once the link answers: now it could only wait for one.
func (b *Bar) SetConnection(state string) (released bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.connection = safeLabel(state)
	if state == "reconnecting" && b.suspended {
		b.suspended = false
		b.scrollDirty = true
	}
	if state == "connected" && b.alternate && b.activeLocked() && b.fullscreen == FullscreenHide && !b.recording &&
		b.ansiState == byte(parser.GroundState) && !b.appCursorSaved && !b.synchronized {
		b.clearLocked()
		b.suspended, released = true, true
	}
	b.drawLocked()
	return released
}

// SetTransport records the transport used by the active terminal connection.
// It is rendered as the final d/q/w marker independently of configurable
// widgets: direct, relay QUIC, and relay WSS respectively. Unknown or empty
// values hide the marker until the next selection is observed.
func (b *Bar) SetTransport(transport string) {
	b.mu.Lock()
	switch strings.ToLower(strings.TrimSpace(transport)) {
	case "direct", "d":
		b.transport = "d"
	case "relay", "quic", "q":
		b.transport = "q"
	case "wss", "w":
		b.transport = "w"
	default:
		b.transport = ""
	}
	b.drawLocked()
	b.mu.Unlock()
}

// SetDebugVersions exposes the exact local CLI and remote runtime builds for
// this terminal connection. It is separate from configurable widgets so the
// per-session --debug flag cannot silently hide it through saved layout state.
func (b *Bar) SetDebugVersions(local, remote string) {
	b.mu.Lock()
	b.localVersion = safeLabel(local)
	b.remoteVersion = safeLabel(remote)
	b.drawLocked()
	b.mu.Unlock()
}

// SetRecording shows or hides the REC mark, which no layout or width hides, and marks the terminal
// title while the session is recorded.
func (b *Bar) SetRecording(recording bool) {
	b.mu.Lock()
	b.recording = recording
	if recording && b.suspended { // recording started inside a full-screen application: take the bar's row back
		b.suspended = false
		b.scrollDirty = true
		b.notifyViewportLocked()
	}
	b.updateTitleLocked()
	// Painted now, not at the next coalesced redraw: the host sends REC ahead of the session's first output, and the
	// mark must not land after the history that follows.
	b.drawNowLocked()
	b.mu.Unlock()
}

// Text returns the current printable status text. It is useful for terminal
// integrations that need to observe status without inspecting ANSI output.
func (b *Bar) Text() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.textLocked()
}

// Render returns the current full-width bar text without writing terminal
// control sequences. It is useful to integrations that need to observe the
// configured widget layout.
func (b *Bar) Render(width int) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.layoutLocked(width)
}

// Notice temporarily replaces the identity line. Failures take precedence so
// they remain visible until the responsible lifecycle reports recovery.
func (b *Bar) Notice(message string) {
	b.mu.Lock()
	b.notice, b.shorter = safeLabel(message), nil
	b.noticeUntil = time.Now().Add(b.noticeDuration)
	b.loading = false
	b.stopSpinnerLocked()
	b.resetTimerLocked()
	b.drawLocked()
	b.mu.Unlock()
}

// Loading temporarily replaces the center region with an ASCII spinner and
// message. It is used only for work that is actively progressing.
func (b *Bar) Loading(message string) {
	b.mu.Lock()
	b.notice, b.shorter = safeLabel(message), nil
	b.noticeUntil = time.Now().Add(b.noticeDuration)
	b.loading = true
	b.resetTimerLocked()
	b.startSpinnerLocked()
	b.drawLocked()
	b.mu.Unlock()
}

// LoadingPersistent shows active work until another notice or failure replaces it. shorter are the same message with less
// in it, for a window message does not fit.
func (b *Bar) LoadingPersistent(message string, shorter ...string) {
	b.mu.Lock()
	b.notice = safeLabel(message)
	b.shorter = nil
	for _, text := range shorter {
		b.shorter = append(b.shorter, safeLabel(text))
	}
	b.noticeUntil = time.Time{}
	b.loading = true
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	b.startSpinnerLocked()
	b.drawLocked()
	b.mu.Unlock()
}

func (b *Bar) Failure(message string) {
	b.FailureFor("general", message)
}

// FailureFor keeps an error visible until the same lifecycle source recovers.
func (b *Bar) FailureFor(source, message string) {
	b.mu.Lock()
	b.failureOrder++
	b.failures[safeLabel(source)] = failure{message: safeLabel(message), order: b.failureOrder}
	b.loading = false
	b.stopSpinnerLocked()
	b.drawLocked()
	b.mu.Unlock()
}

func (b *Bar) RecoverFailure() {
	b.RecoverFailureFor("general")
}

func (b *Bar) RecoverFailureFor(source string) {
	b.mu.Lock()
	delete(b.failures, safeLabel(source))
	b.drawLocked()
	b.mu.Unlock()
}

func (b *Bar) resetTimerLocked() {
	if b.timer != nil {
		b.timer.Stop()
	}
	delay := time.Until(b.noticeUntil)
	if delay <= 0 {
		delay = time.Millisecond
	}
	b.timer = time.AfterFunc(delay, func() {
		b.mu.Lock()
		if !b.noticeUntil.After(time.Now()) {
			b.notice = ""
			b.loading = false
			b.stopSpinnerLocked()
			b.drawLocked()
		}
		b.mu.Unlock()
	})
}

func (b *Bar) startSpinnerLocked() {
	if !b.loading || b.closed || b.spinnerTimer != nil {
		return
	}
	b.spinnerTimer = time.AfterFunc(120*time.Millisecond, func() {
		b.mu.Lock()
		b.spinnerTimer = nil
		if b.loading && !b.closed && b.noticeActiveLocked() {
			b.spinner = (b.spinner + 1) % 4
			b.drawLocked()
			b.startSpinnerLocked()
		}
		b.mu.Unlock()
	})
}

func (b *Bar) noticeActiveLocked() bool {
	return b.notice != "" && (b.noticeUntil.IsZero() || b.noticeUntil.After(time.Now()))
}

func (b *Bar) stopSpinnerLocked() {
	if b.spinnerTimer != nil {
		b.spinnerTimer.Stop()
		b.spinnerTimer = nil
	}
}
