package browseraccess

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/accessrights"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

/*
 * Access keys: a script, app or webhook sender uses a web tunnel that is not open to anyone with one, without a
 * sign-in. A key belongs to its link, lasts until it is deleted, and works only while the person who made it may still
 * manage the link: that is checked on every use, so there is nothing to revoke when they leave a team. Only its hash is
 * stored. The edge never uses one for a page load.
 */
const (
	accessKeyID = "accesskey"
	// accessKeyPrefix makes a leaked key recognisable to secret scanners and to our own redaction (shared/telemetry/safe).
	accessKeyPrefix  = "pbk_"
	maxAccessKeyName = 64
	// accessKeyUseInterval is how old a key's last use may be before the next one is written.
	accessKeyUseInterval = time.Minute
)

var (
	ErrAccessKeyLimit = errors.New("access key limit reached")
	ErrAccessKeyName  = errors.New("access key name already used")
)

// AccessKey is a key as its link's managers see it.
type AccessKey struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	// Stopped: the person who made it can no longer manage the link, so it opens nothing.
	Stopped bool `json:"stopped,omitempty"`
	creator string
}

// CreatedAccessKey carries the secret, which is shown once.
type CreatedAccessKey struct {
	AccessKey
	Secret string `json:"secret"`
}

// keyedLink reads a live web tunnel that may have keys, for an actor who may change who can open it, or with see only read
// that. It takes the team fence first: the right comes from a team's policy.
func keyedLink(ctx context.Context, tx *db.Tx, actor, kind, id string, now time.Time, see bool) (authority, error) {
	a := authority{kind: kind, id: id}
	if err := teams.LockReads(ctx, tx); err != nil {
		return a, err
	}
	var query string
	switch kind {
	case "tunnel":
		query = `SELECT account_id,created_by_host_id,coalesce(owner_team_id,'') FROM tunnels t WHERE id=$1 AND deleted_at IS NULL AND (expires_at IS NULL OR expires_at>$2)
 AND EXISTS(SELECT 1 FROM tunnel_routes r WHERE r.tunnel_id=t.id AND r.protocol='http' AND r.deleted_at IS NULL)
 AND NOT EXISTS(SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id=t.id AND l.owner_session_kind='lazy_runtime')`
	default:
		return a, ErrInvalid
	}
	if err := tx.QueryRow(ctx, query, id, now).Scan(&a.owner, &a.machine, &a.ownerTeam); err != nil {
		return a, mapMissing(err)
	}
	person := accessrights.Person(ctx)
	if err := requirePolicyManager(ctx, tx, actor, id, person, see); err != nil {
		return a, err
	}
	return applyKeyCreator(ctx, tx, a, actor, person, see)
}

// applyKeyCreator admits an account that may change who can open the link and, where a team governs it, is still let in by
// that team. person: the request is their own, not an API token's (accessrights).
func applyKeyCreator(ctx context.Context, tx *db.Tx, a authority, account string, person, see bool) (authority, error) {
	if _, err := policyRight(ctx, tx, account, a.id, person, see); err != nil {
		return a, err
	}
	team, err := privateGoverningTeam(ctx, tx, a)
	if err != nil || team == "" {
		return a, err
	}
	if err := db.LockTeamReadsFor(ctx, tx, team); err != nil {
		return a, err
	}
	a.team = team
	a.td, err = teams.AuthorizeSharedTx(ctx, tx, account, team, a.kind, a.id, "use")
	if err == teams.ErrForbidden || err == teams.ErrNotFound {
		return a, ErrNotAuthorized
	}
	return a, err
}

// ListAccessKeys lists the link's keys, oldest first.
func (s *Service) ListAccessKeys(ctx context.Context, actor, kind, id string) ([]AccessKey, error) {
	var keys []AccessKey
	now := s.now()
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		link, err := keyedLink(ctx, tx, actor, kind, id, now, true)
		if err != nil {
			return err
		}
		keys, err = linkKeys(ctx, tx, link, actor)
		return err
	})
	return slices.Clip(append([]AccessKey{}, keys...)), err
}

// linkKeys reads the link's keys, oldest first, and which of them stopped.
func linkKeys(ctx context.Context, tx *db.Tx, link authority, actor string) ([]AccessKey, error) {
	rows, err := tx.Query(ctx, `SELECT id,name,created_at,last_used_at,created_by FROM access_keys WHERE resource_kind=$1 AND resource_id=$2 ORDER BY created_at,id`, link.kind, link.id)
	if err != nil {
		return nil, err
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (AccessKey, error) {
		var k AccessKey
		return k, row.Scan(&k.ID, &k.Name, &k.CreatedAt, &k.LastUsedAt, &k.creator)
	})
	if err != nil {
		return nil, err
	}
	for i := range keys {
		if keys[i].creator == actor {
			continue
		}
		switch _, err := applyKeyCreator(ctx, tx, link, keys[i].creator, true, false); err {
		case nil:
		case ErrNotAuthorized:
			keys[i].Stopped = true
		default:
			return nil, err
		}
	}
	return keys, nil
}

// CreateAccessKey makes a key for the link. The caller has refused agents and API tokens.
func (s *Service) CreateAccessKey(ctx context.Context, actor, kind, id, name string) (CreatedAccessKey, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxAccessKeyName || !utf8.ValidString(name) || strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return CreatedAccessKey{}, ErrInvalid
	}
	token, err := secret(accessKeyPrefix)
	if err != nil {
		return CreatedAccessKey{}, err
	}
	key, err := recordID(accessKeyID)
	if err != nil {
		return CreatedAccessKey{}, err
	}
	now := s.now()
	hash := digest(token)
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		link, err := keyedLink(ctx, tx, actor, kind, id, now, false)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('access_keys:'||$1))`, id); err != nil {
			return err
		}
		keys, err := linkKeys(ctx, tx, link, actor)
		if err != nil {
			return err
		}
		// A stopped key in the way of the new one is deleted, not just passed over: it works again when its creator
		// gets the right back, and the link would then have more keys than the limit.
		count, limit := len(keys), limits.Teams().AccessKeysPerTunnel
		for _, k := range keys {
			switch {
			case k.Stopped && (k.Name == name || count >= limit):
				if _, err := tx.Exec(ctx, `DELETE FROM access_keys WHERE id=$1`, k.ID); err != nil {
					return err
				}
				if err := s.auditAccessKey(ctx, tx, "access_key.deleted", actor, kind, id, k.ID, k.Name); err != nil {
					return err
				}
				count--
			case k.Name == name:
				return ErrAccessKeyName
			}
		}
		if count >= limit {
			return ErrAccessKeyLimit
		}
		if _, err := tx.Exec(ctx, `INSERT INTO access_keys(id,token_hash,resource_kind,resource_id,name,created_by,created_at) VALUES($1,$2,$3,$4,$5,$6,$7)`, key, hash[:], kind, id, name, actor, now); err != nil {
			return err
		}
		return s.auditAccessKey(ctx, tx, "access_key.created", actor, kind, id, key, name)
	})
	if err != nil {
		return CreatedAccessKey{}, err
	}
	return CreatedAccessKey{AccessKey: AccessKey{ID: key, Name: name, CreatedAt: now}, Secret: token}, nil
}

// DeleteAccessKey ends a key; its open streams end at their next check (AuthorizeGrant).
func (s *Service) DeleteAccessKey(ctx context.Context, actor, kind, id, key string) error {
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := keyedLink(ctx, tx, actor, kind, id, s.now(), true); err != nil {
			return err
		}
		var name string
		if err := tx.QueryRow(ctx, `DELETE FROM access_keys WHERE id=$1 AND resource_kind=$2 AND resource_id=$3 RETURNING name`, key, kind, id).Scan(&name); err != nil {
			return mapMissing(err)
		}
		return s.auditAccessKey(ctx, tx, "access_key.deleted", actor, kind, id, key, name)
	})
}

func (s *Service) auditAccessKey(ctx context.Context, tx *db.Tx, event, actor, kind, id, key, name string) error {
	return audit.NewWriter(s.db).WriteTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: audit.ActorUser, EventType: event, ResourceType: kind, ResourceID: id,
		Metadata: map[string]any{"access_key_id": key, "access_key_name": name}})
}

// AuthorizeAccessKey admits one request that carries a key.
func (s *Service) AuthorizeAccessKey(ctx context.Context, in AuthorizeRequest) (Authorization, error) {
	hash := digest(in.Token)
	out, err := s.authorizeAccessKey(ctx, in.Host, in.ResourceKind, in.ResourceID, in.RouteID, `token_hash=$1`, hash[:])
	if err != nil {
		return out, err
	}
	// Outside the check, and never waiting for another request's write.
	_, err = s.db.Pool().Exec(ctx, `UPDATE paperboat.access_keys SET last_used_at=$2 WHERE id=(SELECT id FROM paperboat.access_keys
 WHERE id=$1 AND (last_used_at IS NULL OR last_used_at<=$3) FOR UPDATE SKIP LOCKED)`, out.GrantID, out.IssuedAt, out.IssuedAt.Add(-accessKeyUseInterval))
	return out, err
}

func (s *Service) authorizeAccessKey(ctx context.Context, host, kind, id, route, predicate string, key any) (Authorization, error) {
	host, err := validHost(host)
	if err != nil {
		return Authorization{}, ErrInvalid
	}
	if kind != "tunnel" || id == "" || route == "" {
		return Authorization{}, ErrNotAuthorized
	}
	now := s.now()
	var out Authorization
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var grant, creator string
		if err := tx.QueryRow(ctx, `SELECT id,created_by FROM access_keys WHERE `+predicate+` AND resource_kind=$2 AND resource_id=$3`, key, kind, id).Scan(&grant, &creator); err != nil {
			return mapMissing(err)
		}
		a, err := resolveResource(ctx, tx, host, kind, id, route, now)
		if err != nil {
			return err
		}
		if a, err = applyKeyCreator(ctx, tx, a, creator, true, false); err != nil {
			return err
		}
		var mode string
		if err := tx.QueryRow(ctx, `SELECT effective_access_mode,viewer_policy_generation FROM current_tunnel_route_viewer_policy WHERE route_id=$1`, a.route).Scan(&mode, &a.policyGeneration); err != nil {
			return mapMissing(err)
		}
		if !a.gated {
			a.mode = mode
		}
		if a.mode == "public" { // open to anyone: the edge asks nobody
			return ErrNotAuthorized
		}
		// A team link's decision names a membership; a key made by the link's owner has none.
		membership := max(int64(a.td.MembershipGeneration), 1)
		out = Authorization{AccountID: creator, OwnerAccountID: a.owner, ResourceKind: kind, ResourceID: id, ResourceGeneration: a.generation, RouteID: route, RouteGeneration: a.routeGeneration,
			ViewerPolicyGeneration: a.policyGeneration, Hostname: host, AccessMode: a.mode, GrantID: grant, TeamID: a.team, TeamGeneration: int64(a.td.TeamGeneration),
			MembershipGeneration: membership, BindingGeneration: int64(a.td.BindingGeneration), GrantGeneration: int64(a.td.GrantGeneration),
			IssuedAt: now, ExpiresAt: minTime(now.Add(decisionTTL), a.expires), SessionExpiresAt: a.sessionCap, NavigationGated: a.gated, AccessKey: true}
		return nil
	})
	return out, err
}
