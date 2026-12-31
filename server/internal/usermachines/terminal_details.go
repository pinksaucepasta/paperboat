package usermachines

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/machineaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/teaminbox"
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
// granted to a browser only, without the people attached: its viewer has no native way to the machine. Who asks about a
// session they do not manage is told no other account (terminaldetails.ScopeOthers).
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
		people  string // the scope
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
			one = &ask{machine: item.Target}
			if !item.BrowserOnly {
				one.people = terminaldetails.ScopePeople
			}
			if native {
				one.shared = item
			}
			open[key], asks = one, append(asks, one)
		}
		one.ids = append(one.ids, item.ID)
		if item.CanManage {
			one.shared = nil
		} else if !item.BrowserOnly {
			one.people = terminaldetails.ScopeOthers
		}
	}
	for _, one := range asks {
		if held, err := s.heldToCredential(ctx, one.machine.MachineID, "terminal"); err != nil {
			return nil, err
		} else if !held {
			continue
		}
		access := newID("session")
		if one.shared != nil {
			if access, err = s.sharedTerminalAccess(ctx, viewer, *one.shared); errors.Is(err, ErrTerminalSessionNotFound) {
				continue // no longer shared, or closed meanwhile
			} else if err != nil {
				return nil, err
			}
		}
		grant, err := s.signDetails(viewer.AccountID, terminaldetails.Grant{MachineID: one.machine.MachineID, SessionIDs: one.ids,
			EnvironmentID: one.machine.EnvironmentID, MachineGeneration: one.machine.MachineGeneration, AccessSessionID: access}, terminaldetails.Scopes(one.people), terminaldetails.SessionsHash(one.ids))
		if err != nil {
			return nil, err
		}
		grants = append(grants, grant)
	}
	return grants, nil
}

// heldToCredential reports whether the request's own credential, an API token's scope or a recipe's reach, covers a
// machine action, as doing it asks (machineaccess.HeldToCredential).
func (s *Service) heldToCredential(ctx context.Context, machine, capability string) (bool, error) {
	err := machineaccess.HeldToCredential(ctx, s.db.Queries(), machine, capability)
	if errors.Is(err, auth.ErrOutsideTokenScope) || errors.Is(err, auth.ErrOutsideReach) {
		return false, nil
	}
	return err == nil, err
}

func (s *Service) signDetails(account string, grant terminaldetails.Grant, scopes []string, hash string) (terminaldetails.Grant, error) {
	now := s.now().UTC().Truncate(time.Second)
	grant.ExpiresAt = now.Add(terminaldetails.GrantLifetime)
	token, err := admission.Sign(s.controlSigner, mint.CredentialInput{Issuer: s.issuer, Audience: "paperboat-machine", Subject: account, JTI: newID("token"), IssuedAt: now, ExpiresAt: grant.ExpiresAt,
		CredentialClass: terminaldetails.CredentialClass, Scopes: scopes, EnvironmentID: grant.EnvironmentID, MachineID: grant.MachineID,
		UserID: account, AccountID: account, AssignmentID: grant.AccessSessionID, RequestHash: hash})
	grant.Credential = token
	return grant, err
}

// namingMachine is the account's own machine m, or a team's machine it has files on, when it can be asked for names.
const namingMachine = `(m.owner_team_id IS NULL AND m.user_id=$1 OR paperboat.team_machine_capability_allowed($1,m.owner_team_id,m.id,'files')) AND m.deleted_at IS NULL AND m.revoked_at IS NULL AND m.state='online' AND m.online`

// namedRequest is a send r to or from account $1 whose file names machine m has: the receiving machine for the
// recipient, the sending one for the sender.
const namedRequest = `m.id=CASE WHEN r.recipient_account=$1 THEN r.destination_machine_id ELSE r.source_machine_id END
 AND (r.recipient_account=$1 OR r.sender_account=$1) AND r.sealed_keys ? m.id AND NOT ` + teaminbox.RecipientSSODue

// namedDelivery is a delivery d that waits for a phone of account $1 on machine m.
const namedDelivery = `m.id=d.source_machine_id AND d.user_id=$1 AND d.expires_at>now()`

// namesFilesOf is whether a team's machine has file names of userID's own sends to tell them.
func (s *Service) namesFilesOf(ctx context.Context, userID, machineID string) (bool, error) {
	var names bool
	err := s.db.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.user_machines m WHERE m.id=$2 AND m.owner_team_id IS NOT NULL AND `+namingMachine+`
 AND (EXISTS(SELECT 1 FROM paperboat.team_inbox_requests r WHERE `+namedRequest+`) OR EXISTS(SELECT 1 FROM paperboat.phone_deliveries d WHERE `+namedDelivery+`)))`, userID, machineID).Scan(&names)
	return names, err
}

// FileListGrants lets a person's own client have their machines open the sealed file lists of sends to or from them:
// the receiving machine for the recipient, the sending one for the sender. A request that is not the person's, or whose
// machine is offline or got no key, is left out, and so is one a team's SSO sign-in is due for. A request may also be a
// delivery that waits for the person's phone: the machine that keeps it names its files. The names never come here.
func (s *Service) FileListGrants(ctx context.Context, account string, requests []string) ([]terminaldetails.Grant, error) {
	grants := []terminaldetails.Grant{}
	if s.controlSigner == nil {
		return grants, nil
	}
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT m.id,m.environment_id,m.installation_generation,r.request_id,r.manifest_digest,r.sealed_manifest,decode(r.sealed_keys->>m.id,'base64'),r.writer_public,'',r.created_at AS at
 FROM paperboat.team_inbox_requests r JOIN paperboat.user_machines m ON `+namedRequest+`
 WHERE r.request_id=ANY($2) AND `+namingMachine+`
 UNION ALL SELECT m.id,m.environment_id,m.installation_generation,d.id,'',NULL,NULL,NULL,d.phone_id,d.created_at
 FROM paperboat.phone_deliveries d JOIN paperboat.user_machines m ON `+namedDelivery+`
 WHERE d.id=ANY($2) AND `+namingMachine+`
 ORDER BY 1,at DESC,4`, account, requests)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	size := 0
	for rows.Next() {
		var machine terminaldetails.Grant
		var list terminaldetails.SealedList
		if err := rows.Scan(&machine.MachineID, &machine.EnvironmentID, &machine.MachineGeneration, &list.RequestID, &list.ManifestDigest, &list.SealedManifest, &list.SealedKey, &list.WriterPublic, &list.PhoneID, new(time.Time)); err != nil {
			return nil, err
		}
		encoded, err := json.Marshal(list)
		if err != nil {
			return nil, err
		}
		last := len(grants) - 1
		if last < 0 || grants[last].MachineID != machine.MachineID || len(grants[last].Lists) == terminaldetails.MaxSessions || size+len(encoded) > terminaldetails.MaxListsBytes {
			grants, last, size = append(grants, machine), last+1, 0
		}
		grants[last].Lists, size = append(grants[last].Lists, list), size+len(encoded)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	signed := []terminaldetails.Grant{}
	for _, grant := range grants {
		if held, err := s.heldToCredential(ctx, grant.MachineID, "files"); err != nil {
			return nil, err
		} else if !held {
			continue
		}
		grant.AccessSessionID = newID("session")
		if grant, err = s.signDetails(account, grant, []string{terminaldetails.ScopeFiles}, terminaldetails.ListsHash(grant.Lists)); err != nil {
			return nil, err
		}
		signed = append(signed, grant)
	}
	return signed, nil
}

// sharedTerminalAccess is the access session that lets a teammate's own client reach the machine of a session shared
// with them, like opening it does (ConnectSharedTerminalSession); one that still holds is used again.
func (s *Service) sharedTerminalAccess(ctx context.Context, viewer TerminalViewer, item SharedTerminalSession) (string, error) {
	decision, err := teams.NewService(s.db).ResolveTerminalSessionInTeam(ctx, viewer.AccountID, item.ID, item.Sharing.TeamID)
	if errors.Is(err, teams.ErrNotFound) || errors.Is(err, teams.ErrSSORequired) {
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
