package usermachines

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

// TerminalViewer is who wants to see what their listed terminals show: an account in a browser, or in pb or an app
// (CLIClientSessionID; pb also names the machine it runs on).
type TerminalViewer struct {
	AccountID, CLIClientSessionID, SourceMachineID string
}

// TerminalDetailGrants lets viewer ask the machines of sessions what those terminals show and who is attached. It
// grants exactly what the viewer's own catalog lists and nothing else: a session that is not theirs to see, is closed or
// whose machine is offline is left out. The answers never come here. A session seen only through a browser link is
// granted to a browser only, without the people attached: its viewer has no native way to the machine.
func (s *Service) TerminalDetailGrants(ctx context.Context, viewer TerminalViewer, sessions []string) ([]terminaldetails.Grant, error) {
	grants := []terminaldetails.Grant{}
	if s.controlSigner == nil {
		return grants, nil
	}
	items, err := s.terminalSessionCatalog(ctx, viewer.AccountID, sessions)
	if err != nil {
		return nil, err
	}
	type ask struct {
		machine SharedTerminalTarget
		ids     []string
		people  bool
		// shared is a session a teammate shared, while none of the viewer's own is asked for: their own reach the
		// machine by their standing access to it.
		shared *SharedTerminalSession
	}
	var asks []*ask
	open := map[string]*ask{}
	for index := range items {
		item := &items[index]
		native := viewer.CLIClientSessionID != ""
		if item.Target.Status != "ready" || item.DesiredState != "open" || terminalSessionRuntimeClosed(item.RuntimeState) || native && item.BrowserOnly {
			continue
		}
		key := item.Target.MachineID
		if item.BrowserOnly {
			key += "\x00"
		}
		one := open[key]
		if one == nil || len(one.ids) == terminaldetails.MaxSessions {
			one = &ask{machine: item.Target, people: !item.BrowserOnly}
			if native {
				one.shared = item
			}
			open[key], asks = one, append(asks, one)
		}
		one.ids = append(one.ids, item.ID)
		if item.CanManage {
			one.shared = nil
		}
	}
	for _, one := range asks {
		access := newID("session")
		if one.shared != nil {
			if access, err = s.sharedTerminalAccess(ctx, viewer, *one.shared); errors.Is(err, ErrTerminalSessionNotFound) {
				continue // no longer shared, or closed meanwhile
			} else if err != nil {
				return nil, err
			}
		}
		now := s.now().UTC().Truncate(time.Second)
		expires := now.Add(terminaldetails.GrantLifetime)
		token, err := admission.Sign(s.controlSigner, mint.CredentialInput{Issuer: s.issuer, Audience: "paperboat-machine", Subject: viewer.AccountID, JTI: newID("token"), IssuedAt: now, ExpiresAt: expires,
			CredentialClass: terminaldetails.CredentialClass, Scopes: terminaldetails.Scopes(one.people), EnvironmentID: one.machine.EnvironmentID, MachineID: one.machine.MachineID,
			UserID: viewer.AccountID, AccountID: viewer.AccountID, AssignmentID: access, RequestHash: terminaldetails.SessionsHash(one.ids)})
		if err != nil {
			return nil, err
		}
		grants = append(grants, terminaldetails.Grant{MachineID: one.machine.MachineID, SessionIDs: one.ids, Credential: token, ExpiresAt: expires,
			EnvironmentID: one.machine.EnvironmentID, MachineGeneration: one.machine.MachineGeneration, AccessSessionID: access})
	}
	return grants, nil
}

// sharedTerminalAccess is the access session that lets a teammate's own client reach the machine of a session shared
// with them, like opening it does (ConnectSharedTerminalSession); one that still holds is used again.
func (s *Service) sharedTerminalAccess(ctx context.Context, viewer TerminalViewer, item SharedTerminalSession) (string, error) {
	decision, err := teams.NewService(s.db).ResolveTerminalSessionInTeam(ctx, viewer.AccountID, item.ID, item.Sharing.TeamID)
	if errors.Is(err, teams.ErrNotFound) {
		return "", ErrTerminalSessionNotFound
	} else if err != nil {
		return "", err
	}
	var id string
	err = s.db.SQL().QueryRowContext(ctx, `SELECT id FROM user_machine_access_sessions WHERE user_id=$1 AND cli_client_session_id=$2 AND terminal_session_id=$3 AND state='active' AND revoked_at IS NULL
 AND expires_at>now()+make_interval(secs=>$4) AND team_id=$5 AND terminal_role=$6 AND terminal_grant_generation=$7 AND terminal_binding_generation=$8 AND terminal_membership_generation=$9 ORDER BY expires_at DESC LIMIT 1`,
		viewer.AccountID, viewer.CLIClientSessionID, item.ID, terminaldetails.GrantLifetime.Seconds(), decision.TeamID, decision.Role, int64(decision.GrantGeneration), int64(decision.BindingGeneration), int64(decision.MembershipGeneration)).Scan(&id)
	if !errors.Is(err, sql.ErrNoRows) {
		return id, err
	}
	params := sharedTerminalAccessParams(decision, viewer.AccountID, viewer.CLIClientSessionID, item.Target.MachineID, item.Target.EnvironmentID)
	params.ID, params.HelperTerminalSessionID, params.ExpiresAt = newID("session"), newID("token"), admission.Expiry(s.controlSigner, s.now())
	return params.ID, s.createSharedTerminalAccessSession(ctx, params, viewer.SourceMachineID, decision, false)
}

func sharedTerminalAccessParams(decision teams.TerminalSessionDecision, account, client, machine, environment string) dbsqlc.CreateUserMachineAccessSessionParams {
	generation := func(value uint64) sql.NullInt64 { return sql.NullInt64{Int64: int64(value), Valid: true} }
	return dbsqlc.CreateUserMachineAccessSessionParams{UserMachineID: machine, UserID: account, EnvironmentID: environment, CLIClientSessionID: client,
		TeamID: sql.NullString{String: decision.TeamID, Valid: true}, Capabilities: []string{}, OperationID: decision.SessionID, TerminalSessionID: decision.SessionID, TerminalRole: decision.Role,
		TerminalGrantGeneration: generation(decision.GrantGeneration), TerminalBindingGeneration: generation(decision.BindingGeneration),
		TerminalMembershipGeneration: generation(decision.MembershipGeneration), TerminalTeamGeneration: generation(decision.TeamGeneration)}
}
