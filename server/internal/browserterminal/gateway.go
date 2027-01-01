package browserterminal

import (
	"context"
	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"

	"errors"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
	"net/url"
	"slices"
	"sync"
	"time"
)

var ErrForbidden = errors.New("browser terminal access is unavailable")
var ErrHostUnavailable = errors.New("browser terminal host is unavailable")

// ErrMachineEdgeUnavailable means the terminal's machine has no connected route to an edge right now (offline, or its
// runtime carrier is not attached). The console tells the owner so instead of retrying silently.
var ErrMachineEdgeUnavailable = errors.New("the machine's edge connection is down")

// ErrSessionClosed means the owner's terminal has ended or been closed, so no ticket can open it.
var ErrSessionClosed = errors.New("terminal session is closed")

// LimitChecker refuses a newly opened browser terminal past the plan's open terminals limit.
type LimitChecker interface {
	CheckBrowserTerminalLimit(context.Context, Decision) error
}

// TeamSSOGuard records a team's browser link opened without the team's SSO sign-in by somebody who may (teams.SSOGuardTx).
type TeamSSOGuard interface {
	GuardTeamSSO(context.Context, Decision) error
}

var ErrBrowserKeyInvalid = errors.New("browser terminal key digest is invalid")

type Decision struct {
	GuestSessionID        string
	UserID                string
	OwnerAccountID        string // the machine's account, whose transport root the browser pins (not the viewer's or the shell owner's)
	WorkspaceID           string
	TerminalSessionID     string
	InspectorCredentialID string
	RecordingID           string
	MachineID             string
	Inbox                 bool // a machine channel that may manage the machine's Inbox
	EnvironmentID         string
	HostWSSURL            string
	EdgeNodeID            string
	EdgeProcessEpoch      string
	Role                  string
	PolicyGeneration      int64
	TeamGeneration        int64
	MembershipGeneration  int64
	BindingGeneration     int64
	TeamID                string // the team whose browser link lets a member in; empty for the owner, a guest and an email share
}

// Authorizer owns current browser policy and the host's observed PTY process
// generation. Neither a browser ticket nor a team binding is runtime proof.
type Authorizer interface {
	ResolveRole(context.Context, string, string) (Decision, error)
	SnapshotProcess(context.Context, Decision) (int64, error)
}

type TicketAuthority interface {
	Issue(context.Context, Ticket) (Ticket, error)
	ConsumeEdge(ctx context.Context, value, origin, attachmentID string) (Ticket, error)
	ResumeEdge(ctx context.Context, value, origin, attachmentID string) (Ticket, error)
	SessionActive(context.Context, string, string) (bool, error)
}

type Gateway struct {
	AdmissionLifetime    time.Duration
	RecordUsageAdmission func(context.Context, string, string, string, string, string, time.Time) error
	// RecordUsageAttached keeps an attachment counted as an open browser terminal until the given time;
	// RecordUsageDetached ends it when the edge's control connection closes (plan limit: attached only).
	RecordUsageAttached func(ctx context.Context, attachment string, until time.Time) error
	// RecordUsageResumed re-attaches attachment, a terminal's attachment through node that was still
	// attached at since, until until; it returns ErrForbidden for any other attachment.
	RecordUsageResumed func(ctx context.Context, attachment, terminal, node string, since, until time.Time) error
	// RecordUsageDetached leaves an attachment that a resume on another connection extended past until.
	RecordUsageDetached func(ctx context.Context, attachment string, until time.Time) error
	// RecordChannelUsage counts what the machine sends a channel without a terminal (the machine's Inbox, a shared
	// recording) toward the machine's workspace, as a tunnel's visitors count. actor is empty for a visitor.
	RecordChannelUsage func(ctx context.Context, attachment, machine, node, actor string, expires time.Time) error
	// RecordChannelFlow names whose a channel is for the network log when RecordChannelUsage does not count it.
	// The log never refuses or delays an admission, so it returns nothing.
	RecordChannelFlow func(ctx context.Context, attachment, machine, node, actor string, expires time.Time)
	// HoldsCarrier reports whether the edge process holds a valid carrier for the route the decision names: the
	// browser may redeem its ticket at any edge that does. Nil refuses every admission.
	HoldsCarrier func(ctx context.Context, d Decision, nodeID, processEpoch string) (bool, error)
	Tickets      TicketAuthority
	Authorizer   Authorizer
	// SenderNames names who uploads through a terminal to the machine (usermachines.Service.SenderNames); nil names nobody.
	SenderNames    func(ctx context.Context, account, machine, source string) (person, from string, err error)
	Signer         *mint.Provider
	Issuer         string
	AllowedOrigins []string
	// MaxPerSession bounds the live attachments one browser login holds (inspector and recording channels
	// included); nil is unbounded. It is the plan ceiling: the plan limit itself is CheckBrowserTerminalLimit.
	MaxPerSession func() int
	mu            sync.Mutex
	active        map[string]int
	open          map[string]map[chan struct{}]struct{} // by terminal: how to have a connection checked now
}

// Recheck has the terminal's open connections checked now instead of at their next tick. Connections another server
// process holds wait for that tick.
func (g *Gateway) Recheck(terminalSessionID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for check := range g.open[terminalSessionID] {
		select {
		case check <- struct{}{}:
		default: // one is due already
		}
	}
}

// rechecks is a connection's side of Recheck, until done.
func (g *Gateway) rechecks(terminalSessionID string) (check chan struct{}, done func()) {
	check = make(chan struct{}, 1)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.open == nil {
		g.open = map[string]map[chan struct{}]struct{}{}
	}
	if g.open[terminalSessionID] == nil {
		g.open[terminalSessionID] = map[chan struct{}]struct{}{}
	}
	g.open[terminalSessionID][check] = struct{}{}
	return check, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if delete(g.open[terminalSessionID], check); len(g.open[terminalSessionID]) == 0 {
			delete(g.open, terminalSessionID)
		}
	}
}

func (g *Gateway) Issue(ctx context.Context, userID, browserSessionID, terminalSessionID, origin, browserPublicKeySHA256 string) (Ticket, string, Decision, error) {
	return g.issue(ctx, Ticket{UserID: userID, BrowserSessionID: browserSessionID, TerminalSessionID: terminalSessionID, Origin: origin, BrowserPublicKeySHA256: browserPublicKeySHA256})
}

// IssueCLI is Issue for a person in pb: by pb's own sign-in, to watch or type in a terminal shared with them.
func (g *Gateway) IssueCLI(ctx context.Context, userID, cliSessionID, terminalSessionID, origin, browserPublicKeySHA256 string) (Ticket, string, Decision, error) {
	return g.issue(ctx, Ticket{UserID: userID, CLISessionID: cliSessionID, TerminalSessionID: terminalSessionID, Origin: origin, BrowserPublicKeySHA256: browserPublicKeySHA256})
}
func (g *Gateway) IssueGuest(ctx context.Context, guestID, terminalSessionID, origin, browserPublicKeySHA256 string) (Ticket, string, Decision, error) {
	return g.issue(ctx, Ticket{GuestSessionID: guestID, TerminalSessionID: terminalSessionID, Origin: origin, BrowserPublicKeySHA256: browserPublicKeySHA256})
}
func (g *Gateway) issue(ctx context.Context, in Ticket) (Ticket, string, Decision, error) {
	userID, terminalSessionID, origin, browserPublicKeySHA256 := in.subjectID(), in.TerminalSessionID, in.Origin, in.BrowserPublicKeySHA256
	if !in.validResource() || !in.validPrincipal() && in.RecordingShareID != "" {
		return Ticket{}, "", Decision{}, ErrForbidden
	}
	if !validPublicKeySHA256(browserPublicKeySHA256) {
		return Ticket{}, "", Decision{}, ErrBrowserKeyInvalid
	}
	if g == nil || g.Authorizer == nil || !slices.Contains(g.AllowedOrigins, origin) || origin == "" {
		return Ticket{}, "", Decision{}, ErrForbidden
	}
	decision, err := g.resolveTicketRole(ctx, in)
	if err != nil {
		switch {
		case errors.Is(err, usermachines.ErrTerminalBrowserSessionClosed):
			return Ticket{}, "", Decision{}, ErrSessionClosed
		case errors.Is(err, usermachines.ErrMachineCapabilityUnavailable) && !in.terminalLess():
			return Ticket{}, "", Decision{}, ErrMachineEdgeUnavailable
		case errors.Is(err, teams.ErrSSORequired):
			return Ticket{}, "", Decision{}, teams.ErrSSORequired
		case expectedTerminalRejection(err):
			return Ticket{}, "", Decision{}, ErrForbidden
		}
		return Ticket{}, "", Decision{}, unavailableCause(err)
	}
	if !validDecision(decision, userID, terminalSessionID) || decision.InspectorCredentialID != in.InspectorCredentialID || decision.RecordingID != in.RecordingID || in.MachineID != "" && decision.MachineID != in.MachineID {
		return Ticket{}, "", Decision{}, ErrForbidden
	}
	if decision.HostWSSURL == "" {
		if in.terminalLess() {
			return Ticket{}, "", Decision{}, ErrHostUnavailable
		}
		return Ticket{}, "", Decision{}, ErrMachineEdgeUnavailable
	}
	if checker, ok := g.Authorizer.(LimitChecker); ok && !in.terminalLess() {
		if err := checker.CheckBrowserTerminalLimit(ctx, decision); err != nil {
			if errors.Is(err, planlimits.ErrLimitReached) {
				return Ticket{}, "", Decision{}, err
			}
			return Ticket{}, "", Decision{}, unavailableCause(err)
		}
	}
	runtimeURL, err := url.Parse(decision.HostWSSURL)
	if err != nil {
		return Ticket{}, "", Decision{}, unavailableCause(err)
	}
	if runtimeURL.Scheme != "wss" || runtimeURL.Hostname() == "" || runtimeURL.Port() != "" || runtimeURL.Path != "/v1/browser-terminal" || runtimeURL.RawQuery != "" || runtimeURL.Fragment != "" {
		return Ticket{}, "", Decision{}, ErrHostUnavailable
	}
	// The browser dials the runtime hostname itself: any managed edge answers it, and one that does not hold the
	// machine's carrier forwards the TLS stream to the one that does. No edge is named, so none is pinned.
	streamURL := runtimeURL.String()
	ticket, err := g.Tickets.Issue(ctx, Ticket{GuestSessionID: in.GuestSessionID, UserID: in.UserID, BrowserSessionID: in.BrowserSessionID, CLISessionID: in.CLISessionID, TerminalSessionID: terminalSessionID, InspectorCredentialID: in.InspectorCredentialID, RecordingID: in.RecordingID, RecordingShareID: in.RecordingShareID, MachineID: in.MachineID, Origin: origin, Role: decision.Role, PolicyGeneration: decision.PolicyGeneration, TeamGeneration: decision.TeamGeneration, MembershipGeneration: decision.MembershipGeneration, BindingGeneration: decision.BindingGeneration, BrowserPublicKeySHA256: browserPublicKeySHA256})
	if guard, ok := g.Authorizer.(TeamSSOGuard); ok && err == nil && decision.TeamID != "" {
		if err := guard.GuardTeamSSO(ctx, decision); errors.Is(err, teams.ErrSSORequired) {
			return Ticket{}, "", Decision{}, teams.ErrSSORequired
		} else if err != nil {
			return Ticket{}, "", Decision{}, unavailableCause(err)
		}
	}
	return ticket, streamURL, decision, err
}

func validDecision(d Decision, userID, terminalSessionID string) bool {
	return d.UserID == userID && d.TerminalSessionID == terminalSessionID && d.OwnerAccountID != "" && d.WorkspaceID != "" && d.MachineID != "" && d.EnvironmentID != "" && d.PolicyGeneration > 0 && d.TeamGeneration >= 0 && d.MembershipGeneration >= 0 && d.BindingGeneration >= 0 && validRole(d.Role)
}

// sameDecision is sameAccess on the same route: an admission must name the edge that serves the machine now.
func sameDecision(a, b Decision) bool {
	return sameAccess(a, b) && a.HostWSSURL == b.HostWSSURL && a.EdgeNodeID == b.EdgeNodeID && a.EdgeProcessEpoch == b.EdgeProcessEpoch
}

// sameAccess reports whether b grants the access a did: who, which terminal, role and every generation that
// fences it. An attached terminal is checked with it, not sameDecision: its route moving to another edge (a pb
// update's new worker activates its own carrier) is routing, and the edge holding the terminal keeps serving it,
// as Teleport's connection monitor ends a session for a lock or an expired certificate, never a proxy change
// (lib/srv/monitor.go).
func sameAccess(a, b Decision) bool {
	return validDecision(b, a.UserID, a.TerminalSessionID) && a.GuestSessionID == b.GuestSessionID && a.Role == b.Role && a.PolicyGeneration == b.PolicyGeneration && a.TeamGeneration == b.TeamGeneration && a.MembershipGeneration == b.MembershipGeneration && a.BindingGeneration == b.BindingGeneration && a.MachineID == b.MachineID && a.Inbox == b.Inbox && a.InspectorCredentialID == b.InspectorCredentialID && a.RecordingID == b.RecordingID && a.EnvironmentID == b.EnvironmentID && a.OwnerAccountID == b.OwnerAccountID && a.WorkspaceID == b.WorkspaceID
}

func scopeForRole(role string) string {
	switch role {
	case "owner":
		return "terminal:operate"
	case "interactive":
		return "terminal:control"
	default:
		return "terminal:view"
	}
}

func secureID(prefix string) (string, error) {
	value, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return prefix + "_" + value.String(), nil
}

// hold takes a ticket's place among its browser login's live channels, and among its share's readers.
func (g *Gateway) hold(ticket Ticket) (release func(), ok bool) {
	session, share := ticket.principalSessionID(), ticket.RecordingShareID
	if session != share && !g.acquire(session) {
		return nil, false
	}
	if share != "" && !g.acquireUpTo(share, maxShareReaders) {
		if session != share {
			g.release(session)
		}
		return nil, false
	}
	return func() {
		if session != share {
			g.release(session)
		}
		if share != "" {
			g.release(share)
		}
	}, true
}

func (g *Gateway) maxPerSession() int {
	if g.MaxPerSession == nil {
		return 0
	}
	return g.MaxPerSession()
}

func (g *Gateway) acquire(browserSessionID string) bool {
	return g.acquireUpTo(browserSessionID, g.maxPerSession())
}

func (g *Gateway) acquireUpTo(browserSessionID string, limit int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if browserSessionID == "" || limit > 0 && g.active[browserSessionID] >= limit {
		return false
	}
	if g.active == nil {
		g.active = make(map[string]int)
	}
	g.active[browserSessionID]++
	return true
}

func (g *Gateway) release(browserSessionID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active[browserSessionID] > 0 {
		g.active[browserSessionID]--
		if g.active[browserSessionID] == 0 {
			delete(g.active, browserSessionID)
		}
	}
}

// GuestAuthorizer resolves account and code guests through distinct authoritative boundaries.
type GuestAuthorizer interface {
	ResolveGuestRole(context.Context, string, string) (Decision, error)
}
type CLISessionAuthority interface {
	CLISessionActive(ctx context.Context, userID, cliSessionID string) (bool, error)
}
type GuestSessionAuthority interface {
	GuestSessionActive(context.Context, string) (bool, error)
}

func (g *Gateway) resolveTicketRole(ctx context.Context, ticket Ticket) (Decision, error) {
	if ticket.Role == RoleRecording {
		a, ok := g.Authorizer.(RecordingAuthorizer)
		if !ok || ticket.GuestSessionID != "" {
			return Decision{}, ErrForbidden
		}
		var d Decision
		var err error
		if ticket.RecordingShareID != "" {
			d, err = a.ResolveRecordingShare(ctx, ticket.UserID, ticket.RecordingShareID)
			d.UserID = ticket.subjectID()
		} else {
			d, err = a.ResolveRecording(ctx, ticket.UserID, ticket.RecordingID)
		}
		if err != nil {
			return d, err
		}
		if d.Role != RoleRecording || d.RecordingID != ticket.RecordingID {
			return Decision{}, ErrForbidden
		}
		return d, nil
	}
	if ticket.Role == machinechannel.Role {
		a, ok := g.Authorizer.(MachineChannelAuthorizer)
		if !ok || ticket.GuestSessionID != "" {
			return Decision{}, ErrForbidden
		}
		d, err := a.ResolveMachineChannel(ctx, ticket.UserID, ticket.MachineID)
		if err != nil {
			return d, err
		}
		if d.Role != machinechannel.Role || d.MachineID != ticket.MachineID {
			return Decision{}, ErrForbidden
		}
		return d, nil
	}
	if ticket.Role == RoleInspector {
		a, ok := g.Authorizer.(InspectorAuthorizer)
		if !ok || ticket.GuestSessionID != "" {
			return Decision{}, ErrForbidden
		}
		d, err := a.ResolveInspector(ctx, ticket.UserID, ticket.InspectorCredentialID)
		if err != nil {
			return d, err
		}
		if d.Role != RoleInspector || d.InspectorCredentialID != ticket.InspectorCredentialID {
			return Decision{}, ErrForbidden
		}
		return d, nil
	}
	if ticket.GuestSessionID != "" {
		a, ok := g.Authorizer.(GuestAuthorizer)
		if !ok {
			return Decision{}, ErrForbidden
		}
		d, err := a.ResolveGuestRole(ctx, ticket.GuestSessionID, ticket.TerminalSessionID)
		if err != nil {
			return d, err
		}
		if d.GuestSessionID != ticket.GuestSessionID || d.Role == "owner" {
			return Decision{}, ErrForbidden
		}
		return d, nil
	}
	d, err := g.Authorizer.ResolveRole(ctx, ticket.UserID, ticket.TerminalSessionID)
	if err != nil {
		return d, err
	}
	if d.GuestSessionID != "" || ticket.CLISessionID != "" && d.Role == "owner" {
		return Decision{}, ErrForbidden
	}
	return d, nil
}
func (g *Gateway) ticketSessionActive(ctx context.Context, ticket Ticket) (bool, error) {
	if ticket.shareVisitor() {
		return true, nil // no session: resolveTicketRole checks the share itself
	}
	if ticket.GuestSessionID != "" {
		s, ok := g.Tickets.(GuestSessionAuthority)
		if !ok {
			return false, ErrForbidden
		}
		return s.GuestSessionActive(ctx, ticket.GuestSessionID)
	}
	if ticket.CLISessionID != "" {
		s, ok := g.Tickets.(CLISessionAuthority)
		if !ok {
			return false, ErrForbidden
		}
		return s.CLISessionActive(ctx, ticket.UserID, ticket.CLISessionID)
	}
	return g.Tickets.SessionActive(ctx, ticket.UserID, ticket.BrowserSessionID)
}
