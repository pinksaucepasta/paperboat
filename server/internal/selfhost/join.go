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
	err = joinFailure(err, address)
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

// ClaimGlobal claims the machine at address, whose pbh made code, for everyone on this server, and returns the key it is known
// by. The caller proved that an admin added the machine (installation.Machines).
func (s *Service) ClaimGlobal(ctx context.Context, address, code string) (key []byte, err error) {
	if _, port, err := net.SplitHostPort(address); err != nil || port != strconv.Itoa(edgeports.Claim) {
		return nil, &JoinError{"join_refused", fmt.Sprintf("Paperboat adds a machine at its TCP port %d.", edgeports.Claim)}
	}
	if _, err = s.Enroll(ctx, "", EnrollRequest{Address: address, Code: code, Scope: Scope{Kind: "global"}}, true); err != nil {
		return nil, joinFailure(err, address)
	}
	pin, _, err := parseCode(code) // what the machine proved to be
	if err != nil {
		return nil, err
	}
	err = s.database.SQL().QueryRowContext(ctx, `SELECT i.installation_public_key FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
 WHERE i.scope_kind='global' AND i.state='active' AND n.tls_spki_sha256=$1 LIMIT 1`, pin).Scan(&key)
	return key, err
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
