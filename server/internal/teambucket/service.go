// Package teambucket keeps where each workspace's files go: its own S3-compatible bucket (a team's, and on a server
// without plans a person's too; the credentials stored encrypted and never returned), or else, on a server without plans,
// a folder of the server's own S3. Machines archive their terminal recordings there and files wait there for offline
// machines. Everything stored is client-side ciphertext; machines and browsers get short-lived presigned requests from here.
package teambucket

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/emailpolicy"
	"github.com/pinksaucepasta/paperboat/server/internal/ownstorage"
	"github.com/pinksaucepasta/paperboat/server/internal/publicdial"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	shared "github.com/pinksaucepasta/paperboat/shared/teambucket"
)

var (
	ErrForbidden = errors.New("your team role cannot manage the team bucket")
	ErrNotFound  = errors.New("team or bucket not found")
	ErrNeedsTeam = errors.New("the team bucket is a Team plan feature")
	ErrInUse     = errors.New("the bucket has pending files; receive, decline or expire them before changing its location or removing it")
	ErrNoKey     = errors.New("the server has no encryption key for bucket credentials")
	ErrPersonal  = errors.New("a personal workspace has no bucket on this server")
)

type Service struct {
	db     *db.DB
	key    string
	now    func() time.Time
	client func() *http.Client
	// Set by WithoutPlans only.
	noPlans bool
	own     *ownstorage.Storage
}

func New(store *db.DB, encryptionKey string) *Service {
	return &Service{db: store, key: encryptionKey, now: time.Now, client: func() *http.Client { return publicdial.Client(20 * time.Second) }}
}

// WithoutPlans is called on a server without plans, before it serves: a person may connect a bucket of their own, and
// every workspace without one keeps its files in own.
func (s *Service) WithoutPlans(own *ownstorage.Storage) { s.noPlans, s.own = true, own }

// PersonalBuckets reports whether a person may connect their own bucket here.
func (s *Service) PersonalBuckets() bool { return s.noPlans }

// DefaultStorage reports whether every workspace without its own bucket has a store.
func (s *Service) DefaultStorage(ctx context.Context, tx *db.Tx) (bool, error) {
	if s.own == nil {
		return false, nil
	}
	place, err := s.own.Current(ctx, tx)
	if errors.Is(err, ownstorage.ErrKeyLost) { // it has one; uploads wait until its key is entered again
		return true, nil
	}
	return place != nil, err
}

// place is the row of one workspace's own bucket: a team's, or a person's.
type place struct {
	table, column, id string
	personal          bool
}

func teamPlace(team string) place { return place{table: "team_buckets", column: "team_id", id: team} }

func personalPlace(account string) place {
	return place{table: "personal_buckets", column: "account_id", id: account, personal: true}
}

// scope is the workspace as the team_id columns of recordings and waiting files name it.
func (p place) scope() string {
	if p.personal {
		return recording.PersonalScope(p.id)
	}
	return p.id
}

func (p place) authorizeTx(ctx context.Context, tx *db.Tx, account string) error {
	if !p.personal {
		return authorizeTx(ctx, tx, account, p.id)
	}
	// The account is its own owner. The lock orders a save against the account's deletion.
	var found bool
	err := tx.QueryRow(ctx, `SELECT true FROM users WHERE id=$1 AND status='active' FOR SHARE`, p.id).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// authorizeTx checks the team, its Team plan and the account's permission to manage settings.
func authorizeTx(ctx context.Context, tx *db.Tx, account, team string) error {
	if err := teams.LockFor(ctx, tx, team); err != nil {
		return err
	}
	var role *string
	var paid bool
	err := tx.QueryRow(ctx, `SELECT (SELECT CASE WHEN t.owner_account=$2 THEN 'owner' ELSE m.role END FROM team_members m WHERE m.team_id=t.team_id AND m.account_id=$2 AND m.active),team_paid_entitled(t.team_id)
 FROM teams t WHERE t.team_id=$1 AND t.deleted_at IS NULL AND NOT t.suspended`, team, account).Scan(&role, &paid)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && role == nil {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if !teams.Allowed(*role, teams.PermissionSettingsManage) {
		return ErrForbidden
	}
	if !paid {
		return ErrNeedsTeam
	}
	return teams.SSOGuardTx(ctx, tx, team, account)
}

const columns = `endpoint, region, bucket, prefix, path_style, access_key_id, checked_at`

func scan(row interface{ Scan(...any) error }) (shared.Config, error) {
	var c shared.Config
	err := row.Scan(&c.Endpoint, &c.Region, &c.Bucket, &c.Prefix, &c.PathStyle, &c.AccessKeyID, &c.CheckedAt)
	return c, err
}

// Get is GET /v1/teams/{team}/bucket (owners and admins). A team without a bucket gets ErrNotFound.
func (s *Service) Get(ctx context.Context, account, team string) (shared.Config, error) {
	return s.get(ctx, account, teamPlace(team))
}

// GetPersonal is GET /v1/me/bucket.
func (s *Service) GetPersonal(ctx context.Context, account string) (shared.Config, error) {
	return s.get(ctx, account, personalPlace(account))
}

func (s *Service) get(ctx context.Context, account string, p place) (shared.Config, error) {
	var out shared.Config
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := p.authorizeTx(ctx, tx, account); err != nil {
			return err
		}
		var err error
		out, err = scan(tx.QueryRow(ctx, `SELECT `+columns+` FROM `+p.table+` WHERE `+p.column+`=$1`, p.id))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	return out, err
}

// Put is PUT /v1/teams/{team}/bucket. A new or changed bucket, key or secret is checked with a probe object first and
// refused with a *ProbeError naming the failing step; saving the same bucket again changes nothing.
func (s *Service) Put(ctx context.Context, account, team string, in shared.Input) (shared.Config, error) {
	return s.put(ctx, account, teamPlace(team), in)
}

// PutPersonal is PUT /v1/me/bucket, checked as a team's.
func (s *Service) PutPersonal(ctx context.Context, account string, in shared.Input) (shared.Config, error) {
	return s.put(ctx, account, personalPlace(account), in)
}

func (s *Service) put(ctx context.Context, account string, p place, in shared.Input) (shared.Config, error) {
	if s.key == "" {
		return shared.Config{}, ErrNoKey
	}
	if err := in.Validate(); err != nil {
		return shared.Config{}, err
	}
	var current *shared.Config
	var sealed []byte
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := p.authorizeTx(ctx, tx, account); err != nil {
			return err
		}
		if p.personal { // whoever set the storage up could read and delete what the person's machines put there later
			if err := emailpolicy.ConfirmedTx(ctx, tx, account); err != nil {
				return err
			}
		}
		c, err := scan(tx.QueryRow(ctx, `SELECT `+columns+` FROM `+p.table+` WHERE `+p.column+`=$1`, p.id))
		if err == nil {
			current = &c
			return tx.QueryRow(ctx, `SELECT secret FROM `+p.table+` WHERE `+p.column+`=$1`, p.id).Scan(&sealed)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return shared.Config{}, err
	}
	secret := in.SecretAccessKey
	if secret == "" {
		if current == nil {
			return shared.Config{}, shared.ErrInvalid
		}
		if !secrets.SameHost(current.Endpoint, in.Endpoint) {
			return shared.Config{}, secrets.ErrAddressChanged
		}
		if secret, err = secrets.Decrypt(s.key, sealed); err != nil {
			return shared.Config{}, err
		}
	}
	next := shared.Config{Endpoint: in.Endpoint, Region: in.Region, Bucket: in.Bucket, Prefix: in.Prefix, PathStyle: in.PathStyle,
		AccessKeyID: in.AccessKeyID, CheckedAt: s.now().UTC()}
	if current != nil && in.SecretAccessKey == "" && sameBucket(*current, next) {
		return *current, nil // nothing changed: the bucket was already proved
	}
	store, err := newStore(ctx, next, secret, s.client())
	if err != nil {
		return shared.Config{}, err
	}
	if err := store.Probe(ctx); err != nil {
		return shared.Config{}, err
	}
	box, err := secrets.Encrypt(s.key, secret)
	if err != nil {
		return shared.Config{}, err
	}
	var out shared.Config
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := p.authorizeTx(ctx, tx, account); err != nil {
			return err
		}
		// Files waiting in the place this bucket replaces (the old bucket, or the server's storage) would be lost.
		var samePlace bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM `+p.table+` WHERE `+p.column+`=$1 AND endpoint=$2 AND bucket=$3 AND prefix=$4 AND region=$5 AND path_style=$6)`, p.id, next.Endpoint, next.Bucket, next.Prefix, next.Region, next.PathStyle).Scan(&samePlace); err != nil {
			return err
		}
		if !samePlace {
			if err := noPendingFiles(ctx, tx, p.scope()); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO `+p.table+`(`+p.column+`,endpoint,region,bucket,prefix,path_style,access_key_id,secret,checked_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)
 ON CONFLICT(`+p.column+`) DO UPDATE SET endpoint=EXCLUDED.endpoint,region=EXCLUDED.region,bucket=EXCLUDED.bucket,prefix=EXCLUDED.prefix,path_style=EXCLUDED.path_style,
 access_key_id=EXCLUDED.access_key_id,secret=EXCLUDED.secret,checked_at=EXCLUDED.checked_at,updated_at=now()`,
			p.id, next.Endpoint, next.Region, next.Bucket, next.Prefix, next.PathStyle, next.AccessKeyID, box, next.CheckedAt); err != nil {
			return err
		}
		out = next
		// The workspace's machines stopped asking when it had no bucket; their recording policy's notice makes them ask again.
		if p.personal {
			if err := PublishPersonalRecordingPolicyTx(ctx, tx, p.id); err != nil {
				return err
			}
			return auditPersonalTx(ctx, tx, account, "bucket.configured")
		}
		if _, err := tx.Exec(ctx, `SELECT paperboat.publish_team_recording_policy(ARRAY[$1::text])`, p.id); err != nil {
			return err
		}
		return teams.AuditDirectoryChangeTx(ctx, tx, account, p.id, "team_bucket.configured", map[string]any{})
	})
	return out, err
}

func sameBucket(a, b shared.Config) bool {
	return a.Endpoint == b.Endpoint && a.Region == b.Region && a.Bucket == b.Bucket && a.Prefix == b.Prefix && a.PathStyle == b.PathStyle && a.AccessKeyID == b.AccessKeyID
}

// Delete is DELETE /v1/teams/{team}/bucket. Objects already in the bucket stay: they are the team's.
func (s *Service) Delete(ctx context.Context, account, team string) error {
	return s.delete(ctx, account, teamPlace(team))
}

// DeletePersonal is DELETE /v1/me/bucket.
func (s *Service) DeletePersonal(ctx context.Context, account string) error {
	return s.delete(ctx, account, personalPlace(account))
}

func (s *Service) delete(ctx context.Context, account string, p place) error {
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := p.authorizeTx(ctx, tx, account); err != nil {
			return err
		}
		if err := noPendingFiles(ctx, tx, p.scope()); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM `+p.table+` WHERE `+p.column+`=$1`, p.id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if p.personal {
			return auditPersonalTx(ctx, tx, account, "bucket.removed")
		}
		return teams.AuditDirectoryChangeTx(ctx, tx, account, p.id, "team_bucket.removed", map[string]any{})
	})
}

func auditPersonalTx(ctx context.Context, tx *db.Tx, account, action string) error {
	return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: account, ActorType: audit.ActorUser, EventType: action,
		ResourceType: "personal_bucket", ResourceID: account, IdempotencyKey: account + ":" + action + ":" + uuid.NewString(), Metadata: map[string]any{}})
}

// PublishPersonalRecordingPolicyTx tells the account's own machines, which record its personal sessions, to refetch their
// recording policy.
func PublishPersonalRecordingPolicyTx(ctx context.Context, tx *db.Tx, account string) error {
	_, err := tx.Exec(ctx, `SELECT paperboat.publish_machine_topic(coalesce((SELECT array_agg(m.id) FROM user_machines m
 WHERE m.user_id = $1 AND m.deleted_at IS NULL AND m.revoked_at IS NULL AND m.owner_team_id IS NULL), '{}'::text[]), 'recording_policy')`, account)
	return err
}

// StoreFor opens where scope (a team, or recording.PersonalScope of an account) keeps its new files, inside the
// caller's transaction: its own bucket, else its folder of the server's storage. ErrNotFound when it has neither,
// ErrPersonal for a personal workspace on a server with plans.
func (s *Service) StoreFor(ctx context.Context, tx *db.Tx, scope string) (ObjectStore, error) {
	store, err := s.OwnStore(ctx, tx, scope)
	if errors.Is(err, ErrNotFound) {
		return s.ServerStore(ctx, tx, scope)
	}
	return store, err
}

// OwnStore opens scope's own bucket: ErrNotFound when it has connected none.
func (s *Service) OwnStore(ctx context.Context, tx *db.Tx, scope string) (ObjectStore, error) {
	p := teamPlace(scope)
	if recording.IsPersonalScope(scope) {
		if !s.noPlans {
			return nil, ErrPersonal
		}
		p = personalPlace(strings.TrimPrefix(scope, recording.PersonalScope("")))
	}
	var sealed []byte
	var c shared.Config
	err := tx.QueryRow(ctx, `SELECT `+columns+`, secret FROM `+p.table+` WHERE `+p.column+`=$1`, p.id).
		Scan(&c.Endpoint, &c.Region, &c.Bucket, &c.Prefix, &c.PathStyle, &c.AccessKeyID, &c.CheckedAt, &sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if s.key == "" {
		return nil, ErrNoKey
	}
	secret, err := secrets.Decrypt(s.key, sealed)
	if err != nil {
		return nil, err
	}
	store, err := newStore(ctx, c, secret, s.client())
	if err != nil {
		return nil, err
	}
	return store, nil
}

// ServerStore opens scope's folder of the server's storage, as it is in the caller's transaction: ErrNotFound when the server
// has none (or has plans).
func (s *Service) ServerStore(ctx context.Context, tx *db.Tx, scope string) (ObjectStore, error) {
	if s.own == nil {
		return nil, ErrNotFound
	}
	place, err := s.own.Current(ctx, tx)
	if err != nil {
		return nil, err
	}
	if place == nil {
		return nil, ErrNotFound
	}
	store, err := OpenServer(ctx, *place, s.own.Client(*place), scope)
	if err != nil {
		return nil, err
	}
	return store, nil
}

func noPendingFiles(ctx context.Context, tx *db.Tx, scope string) error {
	var pending bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_inbox_requests WHERE team_id=$1 AND stored_prefix<>'' AND stored_deleted_at IS NULL)`, scope).Scan(&pending); err != nil {
		return err
	}
	if pending {
		return ErrInUse
	}
	return nil
}
