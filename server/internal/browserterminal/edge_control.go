// Package browserterminal serves browser terminals: it admits a terminal ticket after checking the
// viewer's policy, the machine's observed terminal session, the plan's open-terminal and bandwidth
// limits, and the machine's route to an edge; it runs the edge-control socket that holds each
// admission reservation; and it carries the terminal protocol, recording, and the console inspector
// channel, which is admitted by an inspector credential instead of a terminal session.
package browserterminal

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/terminalend"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/coder/websocket"
	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
)

// authorityOutageGrace bounds how long an admitted browser attachment survives
// while its live authority check cannot get an answer. Revocations answered by
// the authority still end the attachment on the next 2-second check.
var authorityOutageGrace = 6 * time.Second

// EdgeControlRequest travels on a node-authenticated control socket. Terminal
// content never uses this connection.
type EdgeControlRequest struct {
	Ticket string `json:"ticket"`
	Origin string `json:"origin"`
	Host   string `json:"host"`
	// Resume names the attachment this ticket admitted, when the edge redials a control channel that
	// was cut without an answer (a server rollout's proxy closes it). Every admission check runs again.
	Resume string `json:"resume,omitempty"`
}

type edgeAdmission struct {
	Ticket       Ticket
	Decision     Decision
	Credential   string
	AttachmentID string
	// AttachedUntil is the attached_until this connection last recorded for the attachment.
	AttachedUntil time.Time
}

// counted: a shared recording's visitor, and a machine channel that reads its Inbox (a download is a file transfer).
func (a edgeAdmission) counted() bool {
	return a.Ticket.RecordingShareID != "" || a.Ticket.Role == machinechannel.Role && a.Decision.Inbox
}

// edgeHostURL is the host browser-terminal URL an edge control request names, or ErrForbidden.
func (g *Gateway) edgeHostURL(input EdgeControlRequest, nodeID, processEpoch string) (*url.URL, error) {
	if g == nil || g.Authorizer == nil || g.Signer == nil || nodeID == "" || processEpoch == "" || input.Host == "" || !slices.Contains(g.AllowedOrigins, input.Origin) {
		return nil, ErrForbidden
	}
	urlValue, err := url.Parse("wss://" + input.Host + "/v1/browser-terminal")
	if err != nil || urlValue.Host != input.Host || urlValue.Hostname() == "" || urlValue.Port() != "" || urlValue.User != nil || urlValue.RawQuery != "" || urlValue.Fragment != "" {
		return nil, ErrForbidden
	}
	return urlValue, nil
}

// matchesTicket reports whether the current decision still is the one the ticket was issued for. The ticket names the
// machine's runtime hostname, not an edge: holdsRoute decides whether the redeeming edge may serve it.
func matchesTicket(decision Decision, ticket Ticket, urlValue *url.URL) bool {
	return validDecision(decision, ticket.subjectID(), ticket.TerminalSessionID) && decision.Role == ticket.Role && decision.PolicyGeneration == ticket.PolicyGeneration && decision.TeamGeneration == ticket.TeamGeneration && decision.MembershipGeneration == ticket.MembershipGeneration && decision.BindingGeneration == ticket.BindingGeneration && decision.HostWSSURL == urlValue.String()
}

// holdsRoute reports whether the edge process currently holds a valid carrier for the decision's route, the only edge
// that may serve the machine's terminal (the others forward the browser's stream to it, never decrypting it).
func (g *Gateway) holdsRoute(ctx context.Context, decision Decision, nodeID, processEpoch string) (bool, error) {
	if g.HoldsCarrier == nil {
		return false, nil
	}
	return g.HoldsCarrier(ctx, decision, nodeID, processEpoch)
}

func (g *Gateway) admitEdge(ctx context.Context, input EdgeControlRequest, nodeID, processEpoch string) (edgeAdmission, func(), error) {
	urlValue, err := g.edgeHostURL(input, nodeID, processEpoch)
	if err != nil {
		return edgeAdmission{}, nil, err
	}
	attachmentID, err := secureID("attachment")
	if err != nil {
		return edgeAdmission{}, nil, err
	}
	ticket, err := g.Tickets.ConsumeEdge(ctx, input.Ticket, input.Origin, attachmentID)
	if err != nil {
		if expectedTerminalRejection(err) {
			return edgeAdmission{}, nil, refused(terminalend.Expired, ErrForbidden)
		}
		return edgeAdmission{}, nil, unavailableCause(err)
	}
	release, ok := g.hold(ticket)
	if !ok {
		return edgeAdmission{}, nil, refused(terminalend.TooManyPending, ErrForbidden)
	}
	decision, err := g.resolveTicketRole(ctx, ticket)
	if err != nil {
		release()
		if expectedTerminalRejection(err) {
			return edgeAdmission{}, nil, refused(rejectionReason(err), ErrForbidden)
		}
		return edgeAdmission{}, nil, unavailableCause(err)
	}
	if !matchesTicket(decision, ticket, urlValue) {
		release()
		return edgeAdmission{}, nil, refused(terminalend.NoAccess, ErrForbidden)
	}
	if holds, err := g.holdsRoute(ctx, decision, nodeID, processEpoch); err != nil || !holds {
		release()
		if err != nil {
			return edgeAdmission{}, nil, unavailableCause(err)
		}
		return edgeAdmission{}, nil, refused(terminalend.NoAccess, ErrForbidden)
	}
	if ticket.terminalLess() {
		admit := g.admitInspectorEdge
		switch ticket.Role {
		case RoleRecording:
			admit = g.admitRecordingEdge
		case machinechannel.Role:
			admit = g.admitMachineEdge
		}
		admitted, err := admit(ticket, decision, attachmentID)
		if err == nil && admitted.counted() && g.RecordChannelUsage != nil {
			admitted.AttachedUntil = time.Now().UTC().Add(recording.TicketLifetime)
			err = g.RecordChannelUsage(ctx, attachmentID, decision.MachineID, nodeID, ticket.UserID, admitted.AttachedUntil)
		} else if err == nil && g.RecordChannelFlow != nil {
			g.RecordChannelFlow(ctx, attachmentID, decision.MachineID, nodeID, ticket.UserID, time.Now().UTC().Add(recording.TicketLifetime))
		}
		if err != nil {
			release()
			return edgeAdmission{}, nil, err
		}
		return admitted, release, nil
	}
	snapshotCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	processGeneration, err := g.Authorizer.SnapshotProcess(snapshotCtx, decision)
	cancel()
	if err != nil {
		release()
		if expectedTerminalRejection(err) {
			return edgeAdmission{}, nil, refused(rejectionReason(err), ErrForbidden)
		}
		return edgeAdmission{}, nil, refused(terminalend.MachineUnavailable, unavailableCause(err))
	}
	if processGeneration < 1 {
		release()
		return edgeAdmission{}, nil, refused(terminalend.MachineUnavailable, ErrHostUnavailable)
	}
	current, err := g.resolveTicketRole(ctx, ticket)
	if err != nil {
		release()
		if expectedTerminalRejection(err) {
			return edgeAdmission{}, nil, refused(rejectionReason(err), ErrForbidden)
		}
		return edgeAdmission{}, nil, unavailableCause(err)
	}
	if !sameDecision(decision, current) {
		release()
		return edgeAdmission{}, nil, refused(terminalend.NoAccess, ErrForbidden)
	}
	now := time.Now().UTC()
	jti, err := secureID("token")
	if err != nil {
		release()
		return edgeAdmission{}, nil, err
	}
	actorAccountID := ticket.UserID
	if ticket.GuestSessionID != "" {
		actorAccountID = ""
	}
	issuer, err := admission.New(g.Signer, g.AdmissionLifetime)
	if err != nil {
		release()
		return edgeAdmission{}, nil, err
	}
	var name string
	if g.SenderNames != nil && decision.Role == "owner" { // the only role that may upload
		if name, _, err = g.SenderNames(ctx, actorAccountID, decision.MachineID, ""); err != nil {
			release()
			return edgeAdmission{}, nil, unavailableCause(err)
		}
	}
	credential, err := issuer.Issue(mint.CredentialInput{Issuer: g.Issuer, Audience: "paperboat-machine", Subject: ticket.subjectID(), JTI: jti, IssuedAt: now, CredentialClass: "browser_terminal_operation", Name: name, WorkspaceID: decision.WorkspaceID, ActorAccountID: actorAccountID, Scopes: []string{scopeForRole(decision.Role)}, EnvironmentID: decision.EnvironmentID, AccountID: ticket.subjectID(), MachineID: decision.MachineID, UserID: ticket.subjectID(), SessionID: ticket.TerminalSessionID, BrowserAttachmentID: attachmentID, BrowserPublicKeySHA256: ticket.BrowserPublicKeySHA256, ExpectedGeneration: processGeneration, PolicyGeneration: decision.PolicyGeneration})
	if err != nil {
		release()
		return edgeAdmission{}, nil, err
	}
	if g.RecordUsageAdmission != nil {
		if err := g.RecordUsageAdmission(ctx, attachmentID, decision.MachineID, ticket.TerminalSessionID, nodeID, actorAccountID, credential.ExpiresAt); err != nil {
			release()
			return edgeAdmission{}, nil, err
		}
	}
	return edgeAdmission{Ticket: ticket, Decision: decision, Credential: credential.Token, AttachmentID: attachmentID, AttachedUntil: credential.ExpiresAt}, release, nil
}

// resumeEdge re-admits the attachment a ticket admitted, for an edge whose control channel was cut
// without an answer while its browser stream stayed up. It re-runs admission before anything is
// re-attached: the ticket by its hash and the attachment it admitted, the principal's session and
// account, the current decision against the ticket's generations at this edge process, and the
// attachment's usage row naming this edge node, attached within the resume grace. A revoked
// terminal is refused, never brought back. An inspector channel has no usage row and is not resumed.
// Prior art: tailscale control/controlclient/auto.go re-establishes its control stream with its
// durable identity after a backoff, and the server rebuilds its state from it.
func (g *Gateway) resumeEdge(ctx context.Context, input EdgeControlRequest, nodeID, processEpoch string) (edgeAdmission, func(), error) {
	urlValue, err := g.edgeHostURL(input, nodeID, processEpoch)
	if err != nil || g.RecordUsageResumed == nil {
		return edgeAdmission{}, nil, cmp.Or(err, ErrForbidden)
	}
	ticket, err := g.Tickets.ResumeEdge(ctx, input.Ticket, input.Origin, input.Resume)
	if err != nil {
		if expectedTerminalRejection(err) {
			return edgeAdmission{}, nil, refused(terminalend.Expired, ErrForbidden)
		}
		return edgeAdmission{}, nil, unavailableCause(err)
	}
	if ticket.terminalLess() {
		return edgeAdmission{}, nil, refused(terminalend.Expired, ErrForbidden)
	}
	release, ok := g.hold(ticket)
	if !ok {
		return edgeAdmission{}, nil, refused(terminalend.TooManyPending, ErrForbidden)
	}
	decision, err := g.resolveTicketRole(ctx, ticket)
	if err == nil && !matchesTicket(decision, ticket, urlValue) {
		err = refused(terminalend.Revoked, ErrForbidden) // its grant changed during the gap
	}
	if err == nil {
		if holds, holdErr := g.holdsRoute(ctx, decision, nodeID, processEpoch); holdErr != nil {
			err = holdErr
		} else if !holds {
			err = refused(terminalend.NoAccess, ErrForbidden) // this edge process no longer holds the machine's carrier
		}
	}
	if err == nil {
		var active bool
		if active, err = g.ticketSessionActive(ctx, ticket); err == nil && !active {
			err = refused(terminalend.Revoked, ErrSessionInactive)
		}
	}
	now := time.Now().UTC()
	until := now.Add(g.AdmissionLifetime)
	if err == nil {
		// The edge resumes within authorityOutageGrace of the cut; the rest is edge/server clock slack.
		err = g.RecordUsageResumed(ctx, input.Resume, ticket.TerminalSessionID, nodeID, now.Add(-authorityOutageGrace-4*time.Second), until)
	}
	if err != nil {
		release()
		var answer refusal
		if errors.As(err, &answer) {
			return edgeAdmission{}, nil, err
		}
		if expectedTerminalRejection(err) {
			return edgeAdmission{}, nil, refused(rejectionReason(err), ErrForbidden)
		}
		return edgeAdmission{}, nil, unavailableCause(err)
	}
	return edgeAdmission{Ticket: ticket, Decision: decision, AttachmentID: input.Resume, AttachedUntil: until}, release, nil
}

// ServeEdgeControl holds the admission reservation and checks the browser
// session and exact terminal grant throughout the edge's data connection.
func (g *Gateway) ServeEdgeControl(w http.ResponseWriter, r *http.Request, nodeID, processEpoch string) {
	if r.Method != http.MethodGet || nodeID == "" || processEpoch == "" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	connection, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	defer connection.CloseNow()
	connection.SetReadLimit(16 << 10)
	firstCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	kind, raw, err := connection.Read(firstCtx)
	cancel()
	if err != nil || kind != websocket.MessageText {
		warnInvalidEdgeAdmission(r.Context(), "first_read", err)
		_ = connection.Close(websocket.StatusPolicyViolation, "invalid admission")
		return
	}
	var input EdgeControlRequest
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(&input); err != nil || decoder.Decode(new(any)) != io.EOF {
		warnInvalidEdgeAdmission(r.Context(), "decode", err)
		_ = connection.Close(websocket.StatusPolicyViolation, "invalid admission")
		return
	}
	admit := g.admitEdge
	if input.Resume != "" {
		admit = g.resumeEdge
	}
	admission, release, err := admit(r.Context(), input, nodeID, processEpoch)
	if err != nil {
		reportEdgeAdmissionFailure(r.Context(), err)
		// The edge closes the browser's WebSocket with the code of this reason.
		_ = connection.Close(websocket.StatusPolicyViolation, string(admissionRefusalReason(err)))
		return
	}
	defer release()
	defer func() { g.detachUsage(admission.AttachmentID, admission.AttachedUntil) }()
	check, done := g.rechecks(admission.Ticket.TerminalSessionID)
	defer done()
	response, err := json.Marshal(struct {
		Credential        string `json:"credential"`
		TerminalSessionID string `json:"terminal_session_id"`
		AttachmentID      string `json:"attachment_id"`
		// Counted: every byte to the browser counts toward the machine's workspace, not only file transfers.
		Counted bool `json:"counted,omitempty"`
		// EnvironmentID is the machine's, which the edge reports the bytes under.
		EnvironmentID string `json:"environment_id"`
	}{admission.Credential, edgeHubKey(admission), admission.AttachmentID, admission.counted(), admission.Decision.EnvironmentID})
	if err != nil || connection.Write(r.Context(), websocket.MessageText, response) != nil {
		return
	}
	disconnected := make(chan struct{})
	go func() {
		defer safego.Report()
		defer close(disconnected)
		// A read error or any unsolicited terminal data ends control ownership.
		_, _, _ = connection.Read(r.Context())
	}()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	var outageSince time.Time
	renewedAt := time.Now()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-disconnected:
			return
		case <-check:
		case <-ticker.C:
		}
		checkCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		active, checkErr := g.ticketSessionActive(checkCtx, admission.Ticket)
		if active && checkErr == nil {
			var current Decision
			current, checkErr = g.resolveTicketRole(checkCtx, admission.Ticket)
			active = checkErr == nil && sameAccess(admission.Decision, current)
		}
		cancel()
		if checkErr != nil {
			reportEdgeAdmissionFailure(r.Context(), checkErr)
		}
		if checkErr != nil && !expectedTerminalRejection(checkErr) {
			// The authority could not answer (database or host overload). Keep
			// the attachment for a short bounded grace; any answered refusal
			// still ends it at once.
			if outageSince.IsZero() {
				outageSince = time.Now()
			}
			if time.Since(outageSince) > authorityOutageGrace {
				_ = connection.Close(websocket.StatusPolicyViolation, string(terminalend.EdgeUnavailable))
				return
			}
		} else if !active || checkErr != nil {
			_ = connection.Close(websocket.StatusPolicyViolation, string(liveCheckReason(checkErr)))
			return
		} else {
			outageSince = time.Time{}
		}
		if time.Since(renewedAt) >= attachedRenewInterval && g.RecordUsageAttached != nil {
			renewCtx, done := context.WithTimeout(r.Context(), 2*time.Second)
			until := time.Now().Add(g.AdmissionLifetime)
			if err := g.RecordUsageAttached(renewCtx, admission.AttachmentID, until); err != nil {
				reportEdgeAdmissionFailure(r.Context(), err)
			} else {
				renewedAt, admission.AttachedUntil = time.Now(), until
			}
			done()
		}
		heartbeatCtx, stop := context.WithTimeout(r.Context(), 2*time.Second)
		err = connection.Write(heartbeatCtx, websocket.MessageText, []byte("ok"))
		stop()
		if err != nil {
			return
		}
	}
}

// refusal is an admission refusal that names why, for the edge to tell the browser. It unwraps to the sentinel the
// admission has always returned, so the expected-rejection classification is unchanged.
type refusal struct {
	reason terminalend.Reason
	cause  error
}

func (e refusal) Error() string { return e.cause.Error() }
func (e refusal) Unwrap() error { return e.cause }

func refused(reason terminalend.Reason, cause error) error {
	return refusal{reason: reason, cause: cause}
}

// rejectionReason names an expected rejection of a ticket's terminal.
func rejectionReason(err error) terminalend.Reason {
	switch {
	case errors.Is(err, usermachines.ErrTerminalBrowserSessionClosed):
		return terminalend.Ended
	case errors.Is(err, ErrTicketInvalid):
		return terminalend.Expired
	}
	return terminalend.NoAccess
}

// admissionRefusalReason is the reason the control channel closes with when the server refuses to admit.
func admissionRefusalReason(err error) terminalend.Reason {
	var named refusal
	switch {
	case errors.As(err, &named):
		return named.reason
	case errors.Is(err, ErrForbidden):
		return terminalend.NoAccess
	case errors.Is(err, ErrHostUnavailable):
		return terminalend.MachineUnavailable
	}
	return terminalend.EdgeUnavailable
}

// liveCheckReason names why an attached terminal lost its access: its terminal ended, or its access was revoked.
func liveCheckReason(err error) terminalend.Reason {
	if errors.Is(err, usermachines.ErrTerminalBrowserSessionClosed) {
		return terminalend.Ended
	}
	return terminalend.Revoked
}

func reportEdgeAdmissionFailure(ctx context.Context, err error) {
	if err == nil || pureTerminalCancellation(err) {
		return
	}
	if expectedTerminalRejection(err) {
		serverdiagnostics.LoggerWithRequest(ctx, slog.Default()).WarnContext(ctx, "browser terminal edge admission denied", "reason", edgeAdmissionReason(err))
		return
	}
	supportreport.CaptureFromContext(ctx, "paperboat-server", "http_terminal", "service_error", "terminal_host_unavailable", err)
}

// warnInvalidEdgeAdmission names the step at which the edge's first control message failed; the error text (which
// could echo the ticket) is never logged, only whether the 5 s first-read deadline ran out.
func warnInvalidEdgeAdmission(ctx context.Context, stage string, err error) {
	serverdiagnostics.LoggerWithRequest(ctx, slog.Default()).WarnContext(ctx, "browser terminal edge admission invalid", "stage", stage, "deadline_exceeded", errors.Is(err, context.DeadlineExceeded))
}

func edgeAdmissionReason(err error) string {
	if errors.Is(err, ErrForbidden) {
		return "forbidden"
	}
	if errors.Is(err, ErrHostUnavailable) {
		return "host_unavailable"
	}
	return "internal_unavailable"
}

// edgeHubKey is the edge's broadcast key for this connection: the terminal
// session, or the attachment itself for an inspector channel (nothing is
// broadcast to it).
func edgeHubKey(a edgeAdmission) string {
	if a.Ticket.terminalLess() {
		return a.AttachmentID
	}
	return a.Ticket.TerminalSessionID
}

// attachedRenewInterval keeps a live attachment's attached_until ahead of now; it is well inside the
// admission lifetime that bounds it when the server goes away.
const attachedRenewInterval = 30 * time.Second

// detachUsage ends the attachment's count as an open browser terminal, on any exit of its control
// connection (browser close, edge crash, access revoked).
// A resume on another connection (or server) moved attached_until past until; that one owns it now.
func (g *Gateway) detachUsage(attachment string, until time.Time) {
	if g.RecordUsageDetached == nil || attachment == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := g.RecordUsageDetached(ctx, attachment, until); err != nil {
		reportEdgeAdmissionFailure(ctx, err)
	}
}
