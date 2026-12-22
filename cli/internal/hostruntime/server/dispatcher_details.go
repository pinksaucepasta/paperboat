package server

import (
	"context"
	"encoding/json"
	"slices"
	"time"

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
	return d.terminalDetails(ctx, authorization, request.SessionIDs)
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
	return d.terminalDetails(ctx, grant, request.SessionIDs)
}

// terminalDetails says what the terminals the grant names show now, and with ScopePeople who is attached.
func (d *Dispatcher) terminalDetails(ctx context.Context, grant Authorization, ids []string) operation.Outcome {
	claims, ok := grant.Value.(auth.Claims)
	if !ok || !validTerminalDetailsClaims(claims) || !terminaldetails.Names(claims.RequestHash, ids) {
		return failure("not_found_or_forbidden")
	}
	ctx, cancel := context.WithTimeout(ctx, terminalDetailsWait)
	defer cancel()
	type answer struct {
		index    int
		snapshot session.Snapshot
		err      error
	}
	answers := make(chan answer, len(ids))
	for index, id := range ids { // together: a shell that does not answer loses only its own details
		go func() {
			snapshot, err := d.config.Sessions.Snapshot(id)
			answers <- answer{index, snapshot, err}
		}()
	}
	described := make([]*terminaldetails.Session, len(ids))
collect:
	for range ids {
		select {
		case found := <-answers:
			if found.err == nil {
				described[found.index] = terminalDetailsOf(found.snapshot, slices.Contains(claims.Scope, terminaldetails.ScopePeople))
			}
		case <-ctx.Done():
			break collect
		}
	}
	size, out := 0, terminaldetails.Answer{Sessions: []terminaldetails.Session{}}
	for _, one := range described {
		if one == nil {
			continue
		}
		encoded, err := json.Marshal(one)
		if err != nil {
			return failure("unavailable")
		}
		if size += len(encoded) + 1; size > terminalDetailsBytes {
			break
		}
		out.Sessions = append(out.Sessions, *one)
	}
	return result(out)
}

func terminalDetailsOf(snapshot session.Snapshot, people bool) *terminaldetails.Session {
	out := &terminaldetails.Session{SessionID: snapshot.ID, State: string(snapshot.State), Title: snapshot.Title, StartedIn: snapshot.CWD, CurrentDirectory: snapshot.CurrentDirectory,
		ForegroundProcess: snapshot.ForegroundProcess, Columns: int(snapshot.Dimensions.Columns), Rows: int(snapshot.Dimensions.Rows)}
	if people {
		attached := make([]terminaldetails.Participant, 0, len(snapshot.Participants))
		for _, p := range snapshot.Participants {
			attached = append(attached, terminaldetails.Participant{AttachmentID: p.AttachmentID, AccountID: p.AccountID, ClientID: p.ClientID, Role: p.Role, ConnectedAt: p.ConnectedAt})
		}
		out.Participants = &attached
	}
	return out
}
