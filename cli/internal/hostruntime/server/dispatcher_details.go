package server

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/operation"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

const (
	// terminalDetailsBytes leaves room in a control frame; terminals past it are left out and shown without details.
	terminalDetailsBytes = 48 << 10
	// terminalDetailsWait is how long one shell that does not answer may hold back the others.
	terminalDetailsWait = time.Second
)

// nativeTerminalDetails answers pb, the app and the menu bar; the stream was admitted with the grant.
func (d *Dispatcher) nativeTerminalDetails(ctx context.Context, authorization Authorization, payload json.RawMessage) operation.Outcome {
	var request terminaldetails.Request
	if decodeStrict(payload, &request) != nil || request.Action != terminaldetails.Action {
		return failure("invalid_request")
	}
	if authorization.ControlPlane {
		return failure("not_found_or_forbidden")
	}
	return d.answerDetails(ctx, authorization, request.SessionIDs, request.Lists)
}

// grantedTerminalDetails answers a browser on its machine channel; the request carries the grant, which must be the
// channel's own person's.
func (d *Dispatcher) grantedTerminalDetails(ctx context.Context, channel Authorization, request machinechannel.Request) operation.Outcome {
	if d.config.Grants == nil || !d.capabilityEnabled(terminaldetails.Capability) {
		return failure("capability_disabled")
	}
	authorizer, err := d.config.Grants(request.Grant)
	if err != nil {
		return failure("not_found_or_forbidden")
	}
	if closer, ok := authorizer.(AuthorizationCloser); ok {
		defer closer.CloseAuthorization()
	}
	grant, err := authorizer.Authorize(ctx, protocol.Frame{Type: "request", Version: protocol.ProtocolVersion, Capability: terminaldetails.Capability})
	if err != nil || channel.UserID == "" || grant.UserID != channel.UserID {
		return failure("not_found_or_forbidden")
	}
	return d.answerDetails(ctx, grant, request.SessionIDs, request.Lists)
}

// answerDetails answers a grant for terminals or for file lists, whichever the machine still offers.
func (d *Dispatcher) answerDetails(ctx context.Context, grant Authorization, ids []string, lists []terminaldetails.SealedList) operation.Outcome {
	claims, ok := grant.Value.(auth.Claims)
	if !ok || !validTerminalDetailsClaims(claims) {
		return failure("not_found_or_forbidden")
	}
	if slices.Equal(claims.Scope, []string{terminaldetails.ScopeFiles}) {
		if len(ids) > 0 || !terminaldetails.NamesLists(claims.RequestHash, lists) {
			return failure("not_found_or_forbidden")
		}
		return d.fileLists(ctx, lists)
	}
	if len(lists) > 0 || !terminaldetails.Names(claims.RequestHash, ids) {
		return failure("not_found_or_forbidden")
	}
	if !d.capabilityEnabled("terminal.v1") {
		return failure("capability_disabled")
	}
	who := func(string, []session.Participant) []session.Participant { return nil }
	if slices.Contains(claims.Scope, terminaldetails.ScopePeople) {
		who = func(_ string, attached []session.Participant) []session.Participant { return attached }
	} else if slices.Contains(claims.Scope, terminaldetails.ScopeOthers) {
		who = func(id string, attached []session.Participant) []session.Participant {
			return withoutAccounts(id, claims.AccountID, attached)
		}
	}
	return d.terminalDetails(ctx, ids, len(claims.Scope) > 1, who)
}

// fileLists opens the sealed file lists of sends to or from this machine.
func (d *Dispatcher) fileLists(ctx context.Context, lists []terminaldetails.SealedList) operation.Outcome {
	if d.config.OpenFileLists == nil || !d.capabilityEnabled("file-transfer.v1") {
		return failure("capability_disabled")
	}
	opened, err := d.config.OpenFileLists(ctx, lists)
	if err != nil {
		return failure("unavailable")
	}
	return result(terminaldetails.Answer{Sessions: []terminaldetails.Session{}, Lists: within(opened)})
}

// within is the leading part of answers that fits a control frame.
func within[T any](answers []T) []T {
	size := 0
	for i, one := range answers {
		encoded, err := json.Marshal(one)
		if size += len(encoded) + 1; err != nil || size > terminalDetailsBytes {
			return answers[:i]
		}
	}
	return answers
}

// withoutAccounts is attached as viewer sees it, who does not manage the terminal: other people's accounts are PersonIDs.
func withoutAccounts(sessionID, viewer string, attached []session.Participant) []session.Participant {
	out := slices.Clone(attached)
	for i := range out {
		if out[i].AccountID != viewer {
			out[i].AccountID = terminaldetails.PersonID(sessionID, out[i].AccountID)
		}
	}
	return out
}

// terminalDetails says what the terminals show now, and with people who is attached, as who shows it.
func (d *Dispatcher) terminalDetails(ctx context.Context, ids []string, people bool, who func(string, []session.Participant) []session.Participant) operation.Outcome {
	ctx, cancel := context.WithTimeout(ctx, terminalDetailsWait)
	defer cancel()
	// Together, so a shell that does not answer loses only its own details; and it is asked once, however many ask.
	answers := make([]<-chan singleflight.Result, len(ids))
	for index, id := range ids {
		answers[index] = d.snapshots.DoChan(id, func() (any, error) { return d.config.Sessions.Snapshot(id) })
	}
	sessions := []terminaldetails.Session{}
	for _, answer := range answers {
		var found singleflight.Result
		select {
		case found = <-answer:
		case <-ctx.Done():
			select { // the time is up, yet this one may have answered
			case found = <-answer:
			default:
			}
		}
		if snapshot, ok := found.Val.(session.Snapshot); ok && found.Err == nil {
			snapshot.Participants = who(snapshot.ID, snapshot.Participants)
			sessions = append(sessions, *terminalDetailsOf(snapshot, people))
		}
	}
	return result(terminaldetails.Answer{Sessions: within(sessions)})
}

func terminalDetailsOf(snapshot session.Snapshot, people bool) *terminaldetails.Session {
	out := &terminaldetails.Session{SessionID: snapshot.ID, State: string(snapshot.State), Title: snapshot.Title, StartedIn: snapshot.CWD, CurrentDirectory: snapshot.CurrentDirectory,
		ForegroundProcess: snapshot.ForegroundProcess, Columns: int(snapshot.Dimensions.Columns), Rows: int(snapshot.Dimensions.Rows), Status: snapshot.Status}
	if people {
		attached := make([]terminaldetails.Participant, 0, len(snapshot.Participants))
		for _, p := range snapshot.Participants {
			attached = append(attached, terminaldetails.Participant{AttachmentID: p.AttachmentID, AccountID: p.AccountID, ClientID: p.ClientID, Role: p.Role, ConnectedAt: p.ConnectedAt, Typing: p.Typing})
		}
		out.Participants = &attached
	}
	return out
}
