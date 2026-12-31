package selfhost

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/announcements"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/edgeset"
	"github.com/pinksaucepasta/paperboat/server/internal/emailpolicy"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// An owner adds a server to a region of theirs, and an admin a node for everyone (scope global), with one install line. The line carries a join token: pbh sends it with its address and its own claim code, and
// the control plane then claims the machine at that address as whoever made the token (Enroll). A token is for one server, is good for
// joinLifetime, and only its hash is kept.

const (
	joinLifetime = time.Hour
	joinPrefix   = "pbj_"
	joinOpenMax  = 20 // unused tokens of one workspace
)

// JoinError is a refused join: the code and the sentence pbh shows whoever runs the install line.
type JoinError struct{ Code, Message string }

func (e *JoinError) Error() string { return e.Message }

const (
	joinAgain       = "Open Network, then your region, choose Add node and run the new command."
	joinAgainGlobal = "Open Regions in the admin panel, then the region, choose Add node and run the new command."
)

// forScope is e for whoever runs the line of scope: a node for everyone is added in the admin panel.
func (e *JoinError) forScope(kind string) *JoinError {
	if kind != "global" {
		return e
	}
	if e == errJoinRight {
		return &JoinError{e.Code, "Whoever made this install command may no longer add nodes. Ask an admin for a new one."}
	}
	return &JoinError{e.Code, strings.Replace(e.Message, joinAgain, joinAgainGlobal, 1)}
}

var (
	errJoinUnknown   = &JoinError{"join_unknown", "This install command is not valid. " + joinAgain}
	errJoinUsed      = &JoinError{"join_used", "This install command was already used for another node. " + joinAgain}
	errJoinExpired   = &JoinError{"join_expired", "This install command has expired: it is good for one hour. " + joinAgain}
	errJoinRegion    = &JoinError{"join_region_removed", "The region this node was meant for was removed. Create it again. " + joinAgain}
	errJoinRight     = &JoinError{"join_not_allowed", "Whoever made this install command may no longer add nodes to this workspace. Ask an admin of the workspace for a new one."}
	errJoinSuspended = &JoinError{"join_not_allowed", "This team is suspended. Contact support."}
)

// Join is a server that is being added, as the console follows it.
type Join struct {
	JoinID    string    `json:"join_id"`
	ExpiresAt time.Time `json:"expires_at"`
	// ServerID is the server once it is added.
	ServerID string `json:"server_id,omitempty"`
	// Notice is what differs for this node, said before anything is installed; only when it is created.
	Notice string `json:"notice,omitempty"`
	// Failure says why the last try failed; pbh keeps trying while it can.
	Failure string `json:"failure,omitempty"`
	// Ports is what the last try saw from outside, when closed ports are why it failed: a node for everyone is added once they are open.
	Ports *ServerPorts `json:"ports,omitempty"`
}

// fullNodeID is the region part of the address (NodePrefix), "-" and the node ID that was typed.
func fullNodeID(prefix, node string) (string, error) {
	id, err := installation.FullNodeID(prefix, node)
	if err != nil {
		text := err.Error()
		return "", invalidRegion("%s", strings.ToUpper(text[:1])+text[1:]+".")
	}
	return id, nil
}

// CreateJoin makes the token for a new server called name in region, and returns it: it cannot be read again. node is the node
// ID as typed: the server is stored under fullNodeID, which stays when the region gets another name. What there is room
// for is decided when it joins; what is full is told now.
func (s *Service) CreateJoin(ctx context.Context, actor string, scope Scope, region, node, name string, operator bool) (out Join, token string, err error) {
	name = strings.TrimSpace(name)
	if !validLabel(name, serverNameMax) {
		return out, "", errServerName
	}
	if scope, err = s.nodeScope(ctx, actor, scope, true, operator); err != nil {
		return out, "", err
	}
	if err = s.confirmed(ctx, actor, scope); err != nil {
		return out, "", err
	}
	out = Join{JoinID: "join_" + randomIdentity(), ExpiresAt: s.now().UTC().Add(joinLifetime)}
	token = joinPrefix + randomToken(32)
	err = s.withRegionTx(ctx, actor, scope, func(tx *sql.Tx) error {
		if err := s.joinRegion(ctx, tx, scope, region); err != nil {
			return err
		}
		has, err := placeFor(findSQL(ctx, tx), scope, "")
		if err != nil {
			return err
		}
		out.Notice = has.notice()
		id, err := fullNodeID(NodePrefix(region), node)
		if err != nil {
			return err
		}
		if operator && s.Names != nil && !s.Names.ownName(s.Names.NodeName(id)) {
			return invalidRegion("A node can’t have the address %s. Choose another node ID.", s.Names.NodeName(id))
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM paperboat.selfhost_join_tokens WHERE scope_kind=$1 AND scope_id=$2 AND expires_at<now()-interval '1 day'`, scope.Kind, scope.ID); err != nil {
			return err
		}
		if err = serverIDFree(findSQL(ctx, tx), scope, id, ""); err != nil {
			return err
		}
		if err = s.nodeNameFree(ctx, tx, scope, id); err != nil {
			return err
		}
		var open int
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM paperboat.selfhost_join_tokens WHERE scope_kind=$1 AND scope_id=$2 AND used_at IS NULL AND expires_at>now()`, scope.Kind, scope.ID).Scan(&open); err != nil {
			return err
		}
		if open >= joinOpenMax {
			return &regionError{message: fmt.Sprintf("%d nodes are waiting to be added already. Finish those first, or wait until their install commands expire.", open), base: ErrLimit}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO paperboat.selfhost_join_tokens(id,token_hash,scope_kind,scope_id,region,slug,name,created_by,operator_id,expires_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,CASE WHEN $3<>'global' THEN $8 END,CASE WHEN $3='global' THEN $8 END,$9)`,
			out.JoinID, digest(token), scope.Kind, scope.ID, region, id, name, actor, out.ExpiresAt); err != nil {
			return err
		}
		actorType := audit.ActorUser
		if operator {
			actorType = audit.ActorAdmin
		}
		// Staff's node for everyone is of no workspace, so no customer's log shows it.
		return audit.WriteSQLTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: actorType, EventType: "server.line_created", ResourceType: "selfhost_installation", ResourceID: out.JoinID,
			TargetName: name, Metadata: map[string]any{"scope_kind": scope.Kind, "scope_id": scope.ID, "name": name, "region": region}})
	})
	if err != nil {
		return Join{}, "", err
	}
	return out, token, nil
}

// confirmed refuses an account whose person has not signed in to it themselves yet (emailpolicy.ConfirmedTx): a node stays, whoever
// added it. The nodes for everyone are staff's, who have no such account.
func (s *Service) confirmed(ctx context.Context, actor string, scope Scope) error {
	if scope.Kind == "global" {
		return nil
	}
	return s.database.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return emailpolicy.ConfirmedTx(ctx, tx, actor) })
}

// GetJoin reads how far adding a server is.
func (s *Service) GetJoin(ctx context.Context, actor, id string, operator bool) (Join, error) {
	out := Join{JoinID: id}
	var scope Scope
	if !s.available() || actor == "" {
		return out, ErrUnauthorized
	}
	var ports []byte
	err := s.database.SQL().QueryRowContext(ctx, `SELECT scope_kind,scope_id,expires_at,CASE WHEN used_at IS NOT NULL THEN coalesce(server_id,'') ELSE '' END,failure,ports FROM paperboat.selfhost_join_tokens WHERE id=$1`, id).
		Scan(&scope.Kind, &scope.ID, &out.ExpiresAt, &out.ServerID, &out.Failure, &ports)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrServerNotFound
	}
	if err != nil {
		return out, err
	}
	if err = s.seeScope(ctx, actor, scope, operator); err != nil {
		return Join{JoinID: id}, err
	}
	seen := map[string]string{}
	if err = json.Unmarshal(ports, &seen); err == nil && len(seen) > 0 {
		list := serverPorts(true, true, seen, "")
		out.Ports = &list
	}
	return out, err
}

// joining is a token that may still be used, with what the server it is for gets.
type joining struct {
	id, maker, region, slug, name string
	scope                         Scope
	reserved                      bool // a machine has its place already, and only that one may still use the token
}

func (j *joining) global() bool { return j.scope.Kind == "global" }

// openJoin reads the token's row and refuses one that may not be used now. The maker's right is checked again here, not only when the
// token was made.
func (s *Service) openJoin(ctx context.Context, token string) (*joining, error) {
	if !s.available() {
		return nil, ErrUnauthorized
	}
	if !strings.HasPrefix(token, joinPrefix) || len(token) > 128 {
		return nil, errJoinUnknown
	}
	var j joining
	var expired, used, region, active bool
	err := s.database.SQL().QueryRowContext(ctx, `SELECT t.id,coalesce(t.created_by,t.operator_id),t.region,t.slug,t.name,t.scope_kind,t.scope_id,t.expires_at<=$2,t.used_at IS NOT NULL,t.installation_public_key IS NOT NULL,
 EXISTS(SELECT 1 FROM paperboat.selfhost_regions r WHERE r.scope_kind=t.scope_kind AND r.scope_id=t.scope_id AND r.slug=t.region)
  OR t.scope_kind<>'global' AND EXISTS(SELECT 1 FROM paperboat.selfhost_server_scopes v WHERE v.scope_kind=t.scope_kind AND v.scope_id=t.scope_id AND v.region=t.region)
  OR t.scope_kind='global' AND EXISTS(SELECT 1 FROM paperboat.operator_regions r WHERE r.id=t.region),
 coalesce(u.status='active',o.status='active' AND o.role='admin',false)
 FROM paperboat.selfhost_join_tokens t LEFT JOIN paperboat.users u ON u.id=t.created_by LEFT JOIN paperboat.operator_accounts o ON o.id=t.operator_id WHERE t.token_hash=$1`, digest(token), s.now().UTC()).
		Scan(&j.id, &j.maker, &j.region, &j.slug, &j.name, &j.scope.Kind, &j.scope.ID, &expired, &used, &j.reserved, &region, &active)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, errJoinUnknown
	case err != nil:
		return nil, err
	case used:
		return nil, errJoinUsed.forScope(j.scope.Kind)
	case expired:
		return nil, errJoinExpired.forScope(j.scope.Kind)
	case !region:
		return nil, errJoinRegion.forScope(j.scope.Kind)
	case !active:
		return nil, errJoinRight.forScope(j.scope.Kind)
	}
	// For a node for everyone the row has said it all: only an active admin of this server makes its line.
	if _, err = s.scopeRight(ctx, j.maker, j.scope, true, j.global()); errors.Is(err, ErrUnauthorized) {
		return nil, errJoinRight
	}
	if err == nil {
		err = s.refuseSuspended(ctx, j.scope)
	}
	if errors.Is(err, teams.ErrSuspended) {
		return nil, errJoinSuspended
	}
	return &j, err
}

// JoinTarget is where a token's server goes: pbh asks before it installs anything, so a line that cannot work changes nothing.
type JoinTarget struct {
	Region string `json:"region"`
	Name   string `json:"name"`
	// Node is what else a node for everyone is set up with; nil on a workspace's own server.
	Node *GlobalNode `json:"node,omitempty"`
}

// GlobalNode is what the server decides about a node for everyone.
type GlobalNode struct {
	EndpointHost  string `json:"endpoint_host"` // empty: this server makes no DNS names, the node uses its address
	TunnelDomain  string `json:"tunnel_domain"`
	RuntimeDomain string `json:"runtime_domain"`
}

func (s *Service) JoinTarget(ctx context.Context, token string) (JoinTarget, error) {
	j, err := s.openJoin(ctx, token)
	if err != nil {
		return JoinTarget{}, err
	}
	// An interrupted install holds its place, which must not refuse the next run; reserve still refuses another machine.
	if !j.reserved {
		if _, err = placeFor(findSQL(ctx, s.database.SQL()), j.scope, ""); err != nil {
			return JoinTarget{}, joinFailure(err, "")
		}
	}
	out := JoinTarget{Region: j.region, Name: j.name}
	if j.global() {
		node := s.Global
		node.EndpointHost = s.joinHost(j)
		out.Node = &node
	}
	return out, nil
}

// joinHost is the DNS name of the node for everyone that j adds, "" when this server makes none.
func (s *Service) joinHost(j *joining) string {
	if s.Names == nil {
		return ""
	}
	return s.Names.NodeName(j.slug)
}

// lineIDFree refuses the ID of a node for everyone that an open install line has: that node will take the ID, and its name.
func lineIDFree(find finder, scope Scope, id string) error {
	if scope.Kind != "global" {
		return nil
	}
	err := find(`SELECT 1 FROM paperboat.selfhost_join_tokens WHERE scope_kind=$1 AND scope_id=$2 AND slug=$3 AND used_at IS NULL AND expires_at>now() LIMIT 1`, scope.Kind, scope.ID, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err == nil {
		err = &regionError{message: fmt.Sprintf("An install command for %q is still open. Use that one, wait until it expires (one hour), or choose another node ID.", id), base: ErrServerExists}
	}
	return err
}

// nodeNameFree refuses the ID of a new node for everyone that an open install line has, or whose name a node kept that has another ID now.
func (s *Service) nodeNameFree(ctx context.Context, tx *sql.Tx, scope Scope, id string) error {
	if err := lineIDFree(findSQL(ctx, tx), scope, id); err != nil || scope.Kind != "global" || s.Names == nil {
		return err
	}
	err := s.hostFree(ctx, tx, s.Names.NodeName(id), []byte{})
	if err == nil {
		var taken bool
		taken, err = s.machineSlugTaken(ctx, tx, id)
		if err == nil && taken {
			err = errMachineName
		}
	}
	if errors.Is(err, errMachineName) {
		err = &regionError{message: fmt.Sprintf("Another node still has the address %s. Choose another node ID.", s.Names.NodeName(id)), base: ErrServerExists}
	}
	return err
}

// JoinServer claims the machine at address, whose pbh made code, for the workspace the token is of.
func (s *Service) JoinServer(ctx context.Context, token, address, code string) error {
	j, err := s.openJoin(ctx, token)
	if err != nil {
		return err
	}
	// Only the port pbh answers claims on: a token does not make this server dial others.
	if _, port, splitErr := net.SplitHostPort(address); splitErr != nil || port != strconv.Itoa(edgeports.Claim) {
		return &JoinError{"join_refused", fmt.Sprintf("Paperboat adds a node at its TCP port %d. Run the install command without --claim-listen.", edgeports.Claim)}
	}
	_, err = s.Enroll(ctx, j.maker, EnrollRequest{Address: address, Code: code, Scope: j.scope, join: j}, j.global())
	if errors.Is(err, ErrUnauthorized) {
		if _, again := s.openJoin(ctx, token); again != nil {
			return again // the maker lost the right, or the token its use, meanwhile
		}
	}
	return s.joinEnded(ctx, j, err, address)
}

// joinEnded keeps why adding the server failed for whoever waits in the console.
func (s *Service) joinEnded(ctx context.Context, j *joining, tried error, address string) error {
	err := joinFailure(tried, address)
	failure := ""
	seen := map[string]string{}
	if closed := (*PortCheckError)(nil); errors.As(tried, &closed) {
		seen = closed.seen()
	}
	if refused := (*JoinError)(nil); errors.As(err, &refused) {
		if refused.Code == errJoinUsed.Code {
			return err // another machine is being added with it: its own progress stays shown
		}
		failure = refused.Message
	}
	ports, _ := json.Marshal(seen)
	store, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, storeErr := s.database.SQL().ExecContext(store, `UPDATE paperboat.selfhost_join_tokens SET failure=$2,ports=$3::jsonb WHERE id=$1 AND (failure<>$2 OR ports<>$3::jsonb) AND used_at IS NULL`, j.id, announcements.Clip(failure, 400), string(ports))
	return errors.Join(err, storeErr)
}

// JoinNode uses an install line on a machine that is a node of this server already, which its runtime credential shows: the token's
// workspace uses it from now on, or has it when it was nobody's. The same line on the same machine again changes nothing.
func (s *Service) JoinNode(ctx context.Context, token, credential string) error {
	return s.nodeLine(ctx, token, credential, false)
}

// CheckNode is JoinNode's answer without the change: pbh asks for it before it touches the running node.
func (s *Service) CheckNode(ctx context.Context, token, credential string) error {
	return s.nodeLine(ctx, token, credential, true)
}

var errOnlyChecked = errors.New("the install command can be used")

func (s *Service) nodeLine(ctx context.Context, token, credential string, check bool) error {
	node, err := s.runtimeNode(ctx, credential)
	if errors.Is(err, ErrUnauthorized) {
		return &JoinError{"join_refused", "This Paperboat server does not know this machine any more. Run `pbh uninstall --remove-data` on it, then the install command again."}
	}
	if err != nil {
		return err
	}
	var server sql.NullString
	var everyone bool
	if err = s.database.SQL().QueryRowContext(ctx, `SELECT server_id,scope_kind='global' FROM paperboat.selfhost_installations WHERE node_id=$1`, node).Scan(&server, &everyone); err != nil {
		return err
	}
	j, err := s.openJoin(ctx, token)
	if err != nil {
		return s.usedHere(ctx, token, server.String, err)
	}
	switch {
	case everyone || !server.Valid:
		return s.joinEnded(ctx, j, &JoinError{"join_refused", "This machine is a node for everyone on this Paperboat server already."}, "")
	case j.global(): // it was never checked as a node for everyone is: its ports, its name, its region
		return s.joinEnded(ctx, j, &JoinError{"join_refused", "This machine is a node of a workspace already. Run `pbh uninstall --remove-data` on it, then the install command again."}, "")
	}
	// lockScope's lock, taken before the serializable transaction: inside it, the checks would read what was there before the wait.
	err = s.database.InTxUnderSessionLock(ctx, j.scope.lockKey(), scopeLockSeed, func(ctx context.Context, tx *db.Tx) error {
		if err := s.joinNode(ctx, tx, j, server.String); err != nil || !check {
			return err
		}
		return errOnlyChecked
	})
	if errors.Is(err, errOnlyChecked) {
		return nil
	}
	var taken *InvalidPairError
	if err = portTaken(err); errors.As(err, &taken) {
		err = &JoinError{"join_refused", taken.Message}
	}
	if err = s.joinEnded(ctx, j, s.usedHere(ctx, token, server.String, err), ""); err == nil {
		edgeset.DrainWakesLogged(ctx, s.database)
	}
	return err
}

// usedHere is nil when refused says that the line was used, and it was on this server: the same line again, also while the first one runs.
func (s *Service) usedHere(ctx context.Context, token, server string, refused error) error {
	if used := (*JoinError)(nil); !errors.As(refused, &used) || used.Code != errJoinUsed.Code {
		return refused
	}
	var here bool
	if err := s.database.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.selfhost_join_tokens t JOIN paperboat.selfhost_server_scopes u USING(server_id,scope_kind,scope_id) WHERE t.token_hash=$1 AND t.server_id=$2)`, digest(token), server).Scan(&here); err != nil || here {
		return err
	}
	return refused
}

// joinNode runs under the scope lock of j.
func (s *Service) joinNode(ctx context.Context, tx *db.Tx, j *joining, server string) error {
	find := findTx(ctx, tx)
	err := lockMaker(find, j)
	if err == nil {
		err = lockTeamWrite(find, j.maker, j.scope)
	}
	if errors.Is(err, ErrUnauthorized) {
		return errJoinRight
	}
	if err != nil {
		return err
	}
	var nobodys bool
	if err = tx.QueryRow(ctx, `SELECT scope_id=server_id AND NOT EXISTS(SELECT 1 FROM paperboat.selfhost_server_accounts a WHERE a.server_id=v.server_id)
 FROM paperboat.selfhost_servers v WHERE server_id=$1 FOR UPDATE`, server).Scan(&nobodys); err != nil {
		return err
	}
	used, err := tx.Exec(ctx, `UPDATE paperboat.selfhost_join_tokens SET used_at=$2,server_id=$3 WHERE id=$1 AND used_at IS NULL AND expires_at>$2 AND installation_public_key IS NULL`, j.id, s.now().UTC(), server)
	if err != nil {
		return err
	}
	if used.RowsAffected() != 1 {
		return errJoinUsed
	}
	if !nobodys {
		err = s.useServer(ctx, tx, j.maker, j.scope, server, j.name, j.region, j.slug)
		switch {
		case errors.Is(err, ErrAlreadyShared):
			return nil
		case errors.Is(err, ErrRegionNotFound):
			return errJoinRegion
		}
		return err
	}
	has, err := mayTakeOver(ctx, tx, j, server)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE paperboat.selfhost_servers SET scope_kind=$2,scope_id=$3,slug=$4,name=$5,region=$6,runs_tunnels=$7,runs_relay=$8,ports_requested_at=now(),created_at=now() WHERE server_id=$1`,
		server, j.scope.Kind, j.scope.ID, j.slug, j.name, j.region, has.tunnel, has.relay); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE paperboat.selfhost_installations SET scope_kind=$2,scope_id=$3,name=$4 WHERE server_id=$1`, server, j.scope.Kind, j.scope.ID, j.name); err != nil {
		return err
	}
	for _, capability := range bothRoles {
		if _, err = settleRole(ctx, tx, server, capability, j.scope, has.runs(capability)); err != nil {
			return err
		}
	}
	return s.auditShare(ctx, tx, "server.enrolled", server, j.name, j.maker, j.scope)
}

// mayTakeOver checks what adding a new node checks, for a node that nobody has any more, and says what it runs.
func mayTakeOver(ctx context.Context, tx *db.Tx, j *joining, server string) (place, error) {
	var known bool
	if err := tx.QueryRow(ctx, `SELECT `+regionKnownSQL, j.scope.Kind, j.scope.ID, j.region).Scan(&known); err != nil {
		return place{}, err
	}
	if !known {
		return place{}, errJoinRegion
	}
	if err := serverIDFree(findTx(ctx, tx), j.scope, j.slug, ""); err != nil {
		return place{}, err
	}
	return placeFor(findTx(ctx, tx), j.scope, server)
}

// joinFailure says what to do about a claim that failed on the machine's side; any other error passes unchanged.
func joinFailure(err error, address string) error {
	var refused *JoinError
	var node *requestNodeFailure
	var region *regionError
	var closed *PortCheckError
	switch {
	case err == nil || errors.As(err, &refused):
		return err
	case errors.Is(err, ErrExpired):
		return &JoinError{"join_refused", "Adding this node took too long. Run the install command again."}
	case errors.Is(err, ErrUnauthorized):
		return &JoinError{"join_refused", fmt.Sprintf("Another machine answers at %s. Run the install command with --endpoint-host and this node’s own public IP address.", address)}
	case errors.Is(err, ErrUnreachable) || errors.As(err, &node) && node.status == 0:
		return &JoinError{"join_unreachable", fmt.Sprintf("Paperboat can’t reach this node at %s. Open TCP %d in your cloud provider’s firewall.", address, edgeports.Claim)}
	case errors.As(err, &closed):
		return &JoinError{"join_unreachable", closed.joinMessage()}
	case errors.Is(err, ErrNodeAddress):
		return &JoinError{"join_refused", fmt.Sprintf("%s is not an IPv4 address Paperboat can use. Run the install command with --endpoint-host and the node’s IPv4 address.", address)}
	case errors.As(err, &region):
		return &JoinError{"join_refused", region.message}
	case errors.Is(err, ErrRevoked), errors.Is(err, ErrUsed):
		return &JoinError{"join_refused", "This machine was added before. Run `pbh uninstall --remove-data` on it, then the install command again."}
	case errors.Is(err, ErrInvalid):
		return &JoinError{"join_refused", fmt.Sprintf("%s is not a public address Paperboat can use. Run the install command with --endpoint-host and the node’s public IP address.", address)}
	}
	return err
}

// reserveServer marks the token as the machine's with key, and stores the server that machine becomes, or finds it on a retry: from here on
// no other machine can use the token. The machine itself may try again until its claim is complete.
func (j *joining) reserveServer(ctx context.Context, tx *sql.Tx, key []byte, claimAddress string, has place, now time.Time) (string, error) {
	address, err := netip.ParseAddrPort(claimAddress)
	if err != nil {
		return "", ErrInvalid
	}
	taken, err := tx.ExecContext(ctx, `UPDATE paperboat.selfhost_join_tokens SET installation_public_key=$2 WHERE id=$1 AND used_at IS NULL AND expires_at>$3
 AND (installation_public_key IS NULL OR installation_public_key=$2)`, j.id, key, now.UTC())
	if err != nil {
		return "", err
	}
	if n, err := taken.RowsAffected(); err != nil || n == 0 {
		return "", errors.Join(err, errJoinUsed)
	}
	server, err := addServer(ctx, tx, key, j.scope, j.slug, j.name, j.region, address.Addr().Unmap().String(), has)
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `UPDATE paperboat.selfhost_join_tokens SET server_id=$2 WHERE id=$1`, j.id, server)
	return server, err
}

// addServer stores the server that the machine with key becomes, running what has says, or finds it on a retry.
func addServer(ctx context.Context, tx *sql.Tx, key []byte, scope Scope, slug, name, region, address string, has place) (server string, err error) {
	err = tx.QueryRowContext(ctx, `SELECT server_id FROM paperboat.selfhost_installations WHERE installation_public_key=$1 AND state='active' AND server_id IS NOT NULL LIMIT 1`, key).Scan(&server)
	if errors.Is(err, sql.ErrNoRows) {
		if err = serverIDFree(findSQL(ctx, tx), scope, slug, ""); err != nil {
			return "", err
		}
		server = "srv_" + randomIdentity()
		_, err = tx.ExecContext(ctx, `INSERT INTO paperboat.selfhost_servers(server_id,scope_kind,scope_id,slug,name,region,address,runs_tunnels,runs_relay) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
			server, scope.Kind, scope.ID, slug, name, region, address, has.tunnel, has.relay)
	}
	return server, err
}

// joinRegion says why no server can be added to region now. It runs under the scope lock.
func (s *Service) joinRegion(ctx context.Context, tx *sql.Tx, scope Scope, region string) error {
	if scope.Kind != "global" {
		known, _, err := regionKnown(ctx, tx, scope, region)
		if err == nil && !known {
			err = ErrRegionNotFound
		}
		return err
	}
	var name string
	var enabled bool
	err := tx.QueryRowContext(ctx, `SELECT display_name,enabled FROM paperboat.operator_regions WHERE id=$1`, region).Scan(&name, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrRegionNotFound
	}
	if err == nil && !enabled {
		err = invalidRegion("%s is turned off. Turn it on in the admin panel under Regions, then add the node.", name)
	}
	return err
}
