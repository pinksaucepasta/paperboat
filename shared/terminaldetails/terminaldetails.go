// Package terminaldetails names what only a machine says about its terminals: the title, the current folder, the
// foreground program and who is attached. A person who may see a terminal reads them from its machine, end-to-end
// encrypted: pb, the app and the menu bar over a native stream, a browser over its machine channel. The server decides
// which terminals and signs that decision; it and the edge never receive the answer.
package terminaldetails

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// CredentialClass is the grant's class; on a native stream the grant is the stream's credential.
	CredentialClass = "terminal_details"
	// Capability is the frame capability of a native request.
	Capability = "terminal.details.v1"
	// Action is the one request, on a native stream and on the browser's machine channel.
	Action = "terminal-details"

	// ScopeRead reads the details. ScopePeople adds who is attached, for who manages the terminals, and ScopeOthers for
	// who does not: other people's accounts are then PersonIDs. Someone who holds only a browser link has neither.
	ScopeRead   = "terminal:details"
	ScopePeople = "terminal:people"
	ScopeOthers = "terminal:others"

	// GrantLifetime bounds how long a withdrawn access still reads.
	GrantLifetime = time.Minute
	// MaxSessions bounds one request, so its answer fits a control frame.
	MaxSessions = 32
)

// Scopes are the scopes of a grant; people is ScopePeople, ScopeOthers or "".
func Scopes(people string) []string {
	if people == "" {
		return []string{ScopeRead}
	}
	return []string{ScopeRead, people}
}

// PersonID stands for an account in one terminal towards people who do not manage it: the machine names who is attached by
// it and the server gives the name that goes with it, so that nobody learns another's account.
func PersonID(session, account string) string {
	sum := sha256.Sum256([]byte(session + "\x00" + account))
	return "person_" + hex.EncodeToString(sum[:8])
}

// ValidScopes reports whether scopes are those of one kind of grant.
func ValidScopes(scopes []string) bool {
	return slices.Equal(scopes, Scopes("")) || slices.Equal(scopes, Scopes(ScopePeople)) || slices.Equal(scopes, Scopes(ScopeOthers)) || slices.Equal(scopes, []string{ScopeFiles})
}

// SessionsHash is the grant's request hash: it names exactly the terminals of one request, in its order.
func SessionsHash(sessions []string) string {
	list, _ := json.Marshal(sessions) // a list of strings always encodes, and unambiguously
	sum := sha256.Sum256(append([]byte("terminal-details\x00"), list...))
	return hex.EncodeToString(sum[:])
}

// Request asks for what the grant names.
type Request struct {
	Action     string   `json:"action"`
	SessionIDs []string `json:"session_ids,omitempty"`
	// Lists asks for file lists instead of terminals (filelists.go).
	Lists []SealedList `json:"lists,omitempty"`
}

// Answer holds the terminals the machine could describe; one it does not have, or that did not answer in time, is absent.
type Answer struct {
	Sessions []Session  `json:"sessions"`
	Lists    []FileList `json:"lists,omitempty"`
}

// Of is what the machine said about each of the asked sessions, ready to show: a machine is not trusted to keep its
// answer to them, or its text free of control and direction characters.
func (a Answer) Of(sessions []string) map[string]Session {
	out := make(map[string]Session, len(sessions))
	for _, one := range a.Sessions {
		if !slices.Contains(sessions, one.SessionID) {
			continue
		}
		one.Title, one.ForegroundProcess = Text(one.Title, 128), Text(one.ForegroundProcess, 128)
		one.StartedIn, one.CurrentDirectory = Text(one.StartedIn, 1024), Text(one.CurrentDirectory, 1024)
		one.Status = one.Status.Clean()
		out[one.SessionID] = one
	}
	return out
}

// Text is value without control and direction characters, at most maximum characters long.
func Text(value string, maximum int) string {
	value = strings.TrimSpace(value)
	out := make([]rune, 0, min(utf8.RuneCountInString(value), maximum))
	for _, r := range value {
		if !unicode.IsControl(r) && !unicode.In(r, unicode.Bidi_Control) && len(out) < maximum {
			out = append(out, r)
		}
	}
	return string(out)
}

type Session struct {
	SessionID string `json:"session_id"`
	State     string `json:"state"`
	Title     string `json:"title,omitempty"`
	// StartedIn is the folder the shell started in, CurrentDirectory where it is now, when the machine can tell.
	StartedIn         string `json:"started_in,omitempty"`
	CurrentDirectory  string `json:"current_directory,omitempty"`
	ForegroundProcess string `json:"foreground_process,omitempty"`
	// Status is what the program says about its work, absent when it says nothing.
	Status  *Status `json:"status,omitempty"`
	Columns int     `json:"columns,omitempty"`
	Rows    int     `json:"rows,omitempty"`
	// Participants is absent without ScopePeople and ScopeOthers, and empty when nobody is attached.
	Participants *[]Participant `json:"participants,omitempty"`
}

// The states of a terminal's program, as people read them.
const (
	StatusWorking  = "working"
	StatusNeedsYou = "needs_you"
	StatusDone     = "done"
	StatusFailed   = "failed"
)

// Status is what the program in a terminal says about its own work (OSC 7501 and its older relatives).
type Status struct {
	State string `json:"state"`
	// Kind is what it needs a person for: permission, question or auth; empty when it did not say.
	Kind string `json:"kind,omitempty"`
	// App is the program's own identifier ("claude-code").
	App     string `json:"app,omitempty"`
	Message string `json:"message,omitempty"`
}

// Clean is a machine's status ready to show; nil when it is none we know.
func (s *Status) Clean() *Status {
	if s == nil || !slices.Contains([]string{StatusWorking, StatusNeedsYou, StatusDone, StatusFailed}, s.State) {
		return nil
	}
	return &Status{State: s.State, Kind: Text(s.Kind, 32), App: Text(s.App, 32), Message: Text(s.Message, 256)}
}

type Participant struct {
	AttachmentID string    `json:"attachment_id"`
	AccountID    string    `json:"account_id"`
	ClientID     string    `json:"client_id"`
	Role         string    `json:"role"`
	ConnectedAt  time.Time `json:"connected_at"`
	Typing       bool      `json:"typing,omitempty"`
}

// Grant is the server's answer for one machine: ask it for exactly SessionIDs, or Lists, with Credential. The rest is what a native
// stream to the machine needs; a browser opens its machine channel instead.
type Grant struct {
	MachineID  string   `json:"machine_id"`
	SessionIDs []string `json:"session_ids,omitempty"`
	// Lists replaces SessionIDs in a grant for file lists.
	Lists             []SealedList `json:"lists,omitempty"`
	Credential        string       `json:"credential"`
	ExpiresAt         time.Time    `json:"expires_at"`
	EnvironmentID     string       `json:"environment_id"`
	MachineGeneration int64        `json:"machine_generation"`
	AccessSessionID   string       `json:"access_session_id"`
}

// Names reports whether sessions may be asked for with a grant of this request hash.
func Names(requestHash string, sessions []string) bool {
	return len(sessions) > 0 && len(sessions) <= MaxSessions && !slices.Contains(sessions, "") && requestHash == SessionsHash(sessions)
}
