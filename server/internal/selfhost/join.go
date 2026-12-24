package selfhost

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/edgeset"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

// An owner adds a server with one install line. The line carries a join token: pbh sends it with its address and its own claim code, and
// the control plane then claims the machine at that address as whoever made the token (Enroll). A token is for one server, is good for
// joinLifetime, and only its hash is kept.
//
// Prior art: teleport's join tokens (lib/web/join_tokens.go), tailscale's one-off auth keys.

const (
	joinLifetime = time.Hour
	joinPrefix   = "pbj_"
	joinOpenMax  = 20 // unused tokens of one workspace
)

// JoinError is a refused join: the code and the sentence pbh shows whoever runs the install line.
type JoinError struct{ Code, Message string }

func (e *JoinError) Error() string { return e.Message }

const joinAgain = "Open Network, then your region, choose Add server and run the new line."

var (
	errJoinUnknown = &JoinError{"join_unknown", "This install line is not valid. " + joinAgain}
	errJoinUsed    = &JoinError{"join_used", "This install line was already used for another server. " + joinAgain}
	errJoinExpired = &JoinError{"join_expired", "This install line has expired: it is good for one hour. " + joinAgain}
	errJoinRegion  = &JoinError{"join_region_removed", "The region this server was meant for was removed. Create it again. " + joinAgain}
	errJoinRight   = &JoinError{"join_not_allowed", "Whoever made this install line may no longer add servers to this workspace. Ask an admin of the workspace for a new one."}
)

// Join is a server that is being added, as the console follows it.
type Join struct {
	JoinID    string    `json:"join_id"`
	ExpiresAt time.Time `json:"expires_at"`
	// ServerID is the server once it is added.
	ServerID string `json:"server_id,omitempty"`
	// Failure says why the last try failed; pbh keeps trying while it can.
	Failure string `json:"failure,omitempty"`
}

// CreateJoin makes the token for a new server id called name in region, and returns it: it cannot be read again.
func (s *Service) CreateJoin(ctx context.Context, actor string, scope Scope, region, id, name string) (out Join, token string, err error) {
	name = strings.TrimSpace(name)
	if err = validServerLabels(id, name); err != nil {
		return out, "", err
	}
	if scope, err = s.regionScope(ctx, actor, scope, true); err != nil {
		return out, "", err
	}
	out = Join{JoinID: "join_" + randomIdentity(), ExpiresAt: s.now().UTC().Add(joinLifetime)}
	token = joinPrefix + randomToken(32)
	err = s.withRegionTx(ctx, actor, scope, func(tx *sql.Tx) error {
		known, _, err := regionKnown(ctx, tx, scope, region)
		if err != nil {
			return err
		}
		if !known {
			return ErrRegionNotFound
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM paperboat.selfhost_join_tokens WHERE scope_kind=$1 AND scope_id=$2 AND expires_at<now()-interval '1 day'`, scope.Kind, scope.ID); err != nil {
			return err
		}
		var taken bool
		var open int
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.selfhost_servers WHERE scope_kind=$1 AND scope_id=$2 AND slug=$3),
 (SELECT count(*) FROM paperboat.selfhost_join_tokens WHERE scope_kind=$1 AND scope_id=$2 AND used_at IS NULL AND expires_at>now())`, scope.Kind, scope.ID, id).Scan(&taken, &open); err != nil {
			return err
		}
		if taken {
			return serverExists(id)
		}
		if open >= joinOpenMax {
			return &regionError{message: fmt.Sprintf("%d servers are waiting to be added already. Finish those first, or wait until their install lines expire.", open), base: ErrLimit}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO paperboat.selfhost_join_tokens(id,token_hash,scope_kind,scope_id,region,slug,name,created_by,expires_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
			out.JoinID, digest(token), scope.Kind, scope.ID, region, id, name, actor, out.ExpiresAt)
		return err
	})
	if err != nil {
		return Join{}, "", err
	}
	return out, token, nil
}

// GetJoin reads how far adding a server is.
func (s *Service) GetJoin(ctx context.Context, actor, id string) (Join, error) {
	out := Join{JoinID: id}
	var scope Scope
	if !s.available() || actor == "" {
		return out, ErrUnauthorized
	}
	err := s.database.SQL().QueryRowContext(ctx, `SELECT scope_kind,scope_id,expires_at,CASE WHEN used_at IS NOT NULL THEN coalesce(server_id,'') ELSE '' END,failure FROM paperboat.selfhost_join_tokens WHERE id=$1`, id).
		Scan(&scope.Kind, &scope.ID, &out.ExpiresAt, &out.ServerID, &out.Failure)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrServerNotFound
	}
	if err != nil {
		return out, err
	}
	if _, err = s.authorizeScope(ctx, actor, scope, false, false); errors.Is(err, ErrUnauthorized) {
		err = ErrServerNotFound
	}
	return out, err
}

// joining is a token that may still be used, with what the server it is for gets.
type joining struct {
	id, maker, region, slug, name string
	scope                         Scope
}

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
	err := s.database.SQL().QueryRowContext(ctx, `SELECT t.id,t.created_by,t.region,t.slug,t.name,t.scope_kind,t.scope_id,t.expires_at<=$2,t.used_at IS NOT NULL,
 EXISTS(SELECT 1 FROM paperboat.selfhost_regions r WHERE r.scope_kind=t.scope_kind AND r.scope_id=t.scope_id AND r.slug=t.region)
  OR EXISTS(SELECT 1 FROM paperboat.selfhost_servers v WHERE v.scope_kind=t.scope_kind AND v.scope_id=t.scope_id AND v.region=t.region),
 u.status='active' FROM paperboat.selfhost_join_tokens t JOIN paperboat.users u ON u.id=t.created_by WHERE t.token_hash=$1`, digest(token), s.now().UTC()).
		Scan(&j.id, &j.maker, &j.region, &j.slug, &j.name, &j.scope.Kind, &j.scope.ID, &expired, &used, &region, &active)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, errJoinUnknown
	case err != nil:
		return nil, err
	case used:
		return nil, errJoinUsed
	case expired:
		return nil, errJoinExpired
	case !region:
		return nil, errJoinRegion
	case !active:
		return nil, errJoinRight
	}
	if _, err = s.authorizeScope(ctx, j.maker, j.scope, true, false); errors.Is(err, ErrUnauthorized) {
		return nil, errJoinRight
	}
	return &j, err
}

// JoinTarget is where a token's server goes: pbh asks before it installs anything, so a line that cannot work changes nothing.
type JoinTarget struct {
	Region string `json:"region"`
	Name   string `json:"name"`
}

func (s *Service) JoinTarget(ctx context.Context, token string) (JoinTarget, error) {
	j, err := s.openJoin(ctx, token)
	if err != nil {
		return JoinTarget{}, err
	}
	return JoinTarget{Region: j.region, Name: j.name}, nil
}

// JoinServer claims the machine at address, whose pbh made code, for the workspace the token is of.
func (s *Service) JoinServer(ctx context.Context, token, address, code string) error {
	j, err := s.openJoin(ctx, token)
	if err != nil {
		return err
	}
	// Only the port pbh answers claims on: a token does not make this server dial others.
	if _, port, splitErr := net.SplitHostPort(address); splitErr != nil || port != strconv.Itoa(edgeports.Claim) {
		return &JoinError{"join_refused", fmt.Sprintf("Paperboat adds a server at its TCP port %d. Run the install line without --claim-listen.", edgeports.Claim)}
	}
	_, err = s.Enroll(ctx, j.maker, EnrollRequest{Address: address, Code: code, Scope: j.scope, join: j}, false)
	if errors.Is(err, ErrUnauthorized) {
		if _, again := s.openJoin(ctx, token); again != nil {
			return again // the maker lost the right, or the token its use, meanwhile
		}
	}
	return s.joinEnded(ctx, j, joinFailure(err, address))
}

// joinEnded keeps why adding the server failed for whoever waits in the console.
func (s *Service) joinEnded(ctx context.Context, j *joining, err error) error {
	failure := ""
	if refused := (*JoinError)(nil); errors.As(err, &refused) {
		if refused == errJoinUsed {
			return err // another machine is being added with it: its own progress stays shown
		}
		failure = refused.Message
	}
	store, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, storeErr := s.database.SQL().ExecContext(store, `UPDATE paperboat.selfhost_join_tokens SET failure=$2 WHERE id=$1 AND failure<>$2 AND used_at IS NULL`, j.id, clip(failure, 400))
	return errors.Join(err, storeErr)
}

// JoinNode uses an install line on a machine that is a node of this server already, which its runtime credential shows: the token's
// workspace uses it from now on, or has it when it was nobody's. The same line on the same machine again changes nothing.
func (s *Service) JoinNode(ctx context.Context, token, credential string) error {
	node, err := s.runtimeNode(ctx, credential)
	if errors.Is(err, ErrUnauthorized) {
		return &JoinError{"join_refused", "This Paperboat server does not know this machine any more. Run `sudo pbh uninstall --remove-data --confirm-remove-data` on it, then the install line again."}
	}
	if err != nil {
		return err
	}
	var server string
	err = s.database.SQL().QueryRowContext(ctx, `SELECT server_id FROM paperboat.selfhost_installations WHERE node_id=$1 AND scope_kind<>'global' AND server_id IS NOT NULL`, node).Scan(&server)
	if errors.Is(err, sql.ErrNoRows) {
		return &JoinError{"join_refused", "This machine is a node for everyone on this Paperboat server already."}
	}
	if err != nil {
		return err
	}
	j, err := s.openJoin(ctx, token)
	if err == errJoinUsed {
		var here bool
		if usedErr := s.database.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.selfhost_join_tokens t JOIN paperboat.selfhost_node_scopes u USING(server_id,scope_kind,scope_id) WHERE t.token_hash=$1 AND t.server_id=$2)`, digest(token), server).Scan(&here); usedErr != nil {
			return usedErr
		}
		if here {
			return nil
		}
	}
	if err != nil {
		return err
	}
	err = s.database.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return s.joinNode(ctx, tx, j, server) })
	var taken *InvalidPairError
	if err = portTaken(err); errors.As(err, &taken) {
		err = &JoinError{"join_refused", taken.Message}
	}
	if err = s.joinEnded(ctx, j, joinFailure(err, "")); err == nil {
		edgeset.DrainWakesLogged(ctx, s.database)
	}
	return err
}

func (s *Service) joinNode(ctx context.Context, tx *db.Tx, j *joining, server string) error {
	if err := requireTeamManager(ctx, tx, j.maker, j.scope); err != nil {
		return errJoinRight
	}
	var owner Scope
	var name string
	if err := tx.QueryRow(ctx, `SELECT scope_kind,scope_id,name FROM paperboat.selfhost_servers WHERE server_id=$1 FOR UPDATE`, server).Scan(&owner.Kind, &owner.ID, &name); err != nil {
		return err
	}
	used, err := tx.Exec(ctx, `UPDATE paperboat.selfhost_join_tokens SET used_at=$2,server_id=$3 WHERE id=$1 AND used_at IS NULL AND expires_at>$2 AND installation_public_key IS NULL`, j.id, s.now().UTC(), server)
	if err != nil {
		return err
	}
	if used.RowsAffected() != 1 {
		return errJoinUsed
	}
	if owner == j.scope {
		return nil
	}
	taken, err := tx.Exec(ctx, `UPDATE paperboat.selfhost_servers v SET scope_kind=$2,scope_id=$3,slug=$4,name=$5,runs_tunnels=true,runs_relay=true,ports_requested_at=now()
 WHERE server_id=$1 AND scope_id=server_id AND NOT EXISTS(SELECT 1 FROM paperboat.selfhost_server_accounts a WHERE a.server_id=v.server_id)`, server, j.scope.Kind, j.scope.ID, j.slug, j.name)
	if err != nil {
		return serverConflict(err, j.slug)
	}
	if taken.RowsAffected() == 0 {
		if err = s.useServer(ctx, tx, j.maker, j.scope, server, name); errors.Is(err, ErrAlreadyShared) {
			return nil
		}
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE paperboat.selfhost_installations SET scope_kind=$2,scope_id=$3,name=$4 WHERE server_id=$1`, server, j.scope.Kind, j.scope.ID, j.name); err != nil {
		return err
	}
	for _, capability := range bothRoles {
		if _, err = settleRole(ctx, tx, server, capability, j.scope, true); err != nil {
			return err
		}
	}
	return s.auditShare(ctx, tx, "server.enrolled", server, j.name, j.maker, j.scope)
}

// joinFailure says what to do about a claim that failed on the machine's side; any other error passes unchanged.
func joinFailure(err error, address string) error {
	var refused *JoinError
	var node *requestNodeFailure
	var region *regionError
	switch {
	case err == nil || errors.As(err, &refused):
		return err
	case errors.Is(err, ErrExpired):
		return &JoinError{"join_refused", "Adding this server took too long. Run the install line again."}
	case errors.Is(err, ErrUnauthorized):
		return &JoinError{"join_refused", fmt.Sprintf("Another machine answers at %s. Run the install line with --endpoint-host and this server’s own public IP address.", address)}
	case errors.Is(err, ErrUnreachable) || errors.As(err, &node) && node.status == 0:
		return &JoinError{"join_unreachable", fmt.Sprintf("Paperboat can’t reach this server at %s. Open TCP %d in your cloud provider’s firewall.", address, edgeports.Claim)}
	case errors.As(err, &region):
		return &JoinError{"join_refused", region.message}
	case errors.Is(err, ErrRevoked), errors.Is(err, ErrUsed):
		return &JoinError{"join_refused", "This machine was added before. Run `sudo pbh uninstall --remove-data --confirm-remove-data` on it, then the install line again."}
	case errors.Is(err, ErrInvalid):
		return &JoinError{"join_refused", fmt.Sprintf("%s is not a public address Paperboat can use. Run the install line with --endpoint-host and the server’s public IP address.", address)}
	}
	return err
}

// reserveServer marks the token as the machine's with key, and stores the server that machine becomes, or finds it on a retry: from here on
// no other machine can use the token. The machine itself may try again until its claim is complete.
func (j *joining) reserveServer(ctx context.Context, tx *sql.Tx, key []byte, claimAddress string, now time.Time) (string, error) {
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
	var server string
	err = tx.QueryRowContext(ctx, `SELECT server_id FROM paperboat.selfhost_installations WHERE installation_public_key=$1 AND state='active' AND server_id IS NOT NULL LIMIT 1`, key).Scan(&server)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		server = "srv_" + randomIdentity()
		if _, err = tx.ExecContext(ctx, `INSERT INTO paperboat.selfhost_servers(server_id,scope_kind,scope_id,slug,name,region,address) VALUES($1,$2,$3,$4,$5,$6,$7)`,
			server, j.scope.Kind, j.scope.ID, j.slug, j.name, j.region, address.Addr().Unmap().String()); err != nil {
			return "", serverConflict(err, j.slug)
		}
	case err != nil:
		return "", err
	}
	_, err = tx.ExecContext(ctx, `UPDATE paperboat.selfhost_join_tokens SET server_id=$2 WHERE id=$1`, j.id, server)
	return server, err
}
