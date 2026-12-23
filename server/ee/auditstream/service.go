// Package auditstream streams a team's audit log to its SIEM (PLAN F19-10): HTTPS (signed NDJSON
// batches, optional auth header, for Splunk HEC, Datadog, Elastic, Axiom, Cribl, Panther or any
// webhook) and S3-compatible storage (gzip NDJSON objects). Delivery is at least once and in
// order, with a cursor per destination and retries with backoff.
package auditstream

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/activity"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/publicdial"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

var (
	ErrForbidden  = errors.New("your team role cannot manage audit log streaming")
	ErrNotFound   = errors.New("team or destination not found")
	ErrInvalid    = errors.New("invalid streaming destination")
	ErrNeedsTeam  = errors.New("audit log streaming is a Team plan feature")
	ErrNoKey      = errors.New("the server has no encryption key for destination credentials")
	ErrNoActivity = errors.New("activity log is unavailable")
)

// Destination is one configured stream; secrets are never returned.
type Destination struct {
	Kind            string     `json:"kind"`
	URL             string     `json:"url"`
	HeaderName      string     `json:"header_name,omitempty"`
	Region          string     `json:"region,omitempty"`
	Bucket          string     `json:"bucket,omitempty"`
	Prefix          string     `json:"prefix,omitempty"`
	AccessKeyID     string     `json:"access_key_id,omitempty"`
	LastDeliveredAt *time.Time `json:"last_delivered_at,omitempty"`
	LastError       string     `json:"last_error,omitempty"`
	FailingSince    *time.Time `json:"failing_since,omitempty"`
	Pending         int        `json:"pending"`
	// IncludeFlows also streams the workspace's final network flow rows ("log":"flow").
	IncludeFlows bool `json:"include_flows"`
	// FlowsPending is the final flow rows not delivered yet (0 while flows are off).
	FlowsPending int `json:"flows_pending"`
	// SigningSecret is returned once, when an HTTPS destination is created.
	SigningSecret string `json:"signing_secret,omitempty"`
	TeamID        string `json:"-"`
	cursor        int64
	flowCursor    int64
	attempts      int
}

// Secrets are stored encrypted, never returned.
type Secrets struct {
	SigningSecret   string `json:"signing_secret,omitempty"`
	HeaderValue     string `json:"header_value,omitempty"`
	SecretAccessKey string `json:"secret_access_key,omitempty"`
}

// Input configures a destination; empty secret fields keep the stored ones.
type Input struct {
	URL             string `json:"url"`
	HeaderName      string `json:"header_name,omitempty"`
	HeaderValue     string `json:"header_value,omitempty"`
	Region          string `json:"region,omitempty"`
	Bucket          string `json:"bucket,omitempty"`
	Prefix          string `json:"prefix,omitempty"`
	AccessKeyID     string `json:"access_key_id,omitempty"`
	SecretAccessKey string `json:"secret_access_key,omitempty"`
	IncludeFlows    bool   `json:"include_flows,omitempty"`
}

// activityLog is the team audit log a stream reads (activity.Service).
type activityLog interface {
	Since(ctx context.Context, ws string, after int64, limit int, settle time.Duration) ([]activity.Event, error)
	Latest(ctx context.Context) (int64, error)
}

type Service struct {
	db          *db.DB
	log         activityLog
	cfg         config.Business
	key         string
	mail        config.TransactionalMail
	mailEnabled bool
	client      func() httpDoer
	now         func() time.Time
}

func New(store *db.DB, log *activity.Service, cfg config.Business, key string, mail config.TransactionalMail, mailEnabled bool) *Service {
	return &Service{db: store, log: log, cfg: cfg, key: key, mail: mail, mailEnabled: mailEnabled,
		client: func() httpDoer { return publicdial.Client(15 * time.Second) }, now: time.Now}
}

// authorizeTx checks the team, its Team plan and the account's permission.
func authorizeTx(ctx context.Context, tx *db.Tx, account, team string, permission teams.Permission) error {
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
	if !teams.Allowed(*role, permission) {
		return ErrForbidden
	}
	if !paid {
		return ErrNeedsTeam
	}
	return teams.SSOGuardTx(ctx, tx, team, account)
}

const destinationColumns = `kind,url,coalesce(header_name,''),coalesce(region,''),coalesce(bucket,''),coalesce(prefix,''),coalesce(access_key_id,''),last_delivered_at,coalesce(last_error,''),failing_since,cursor_sequence,attempts,team_id,include_flows,flow_cursor`

func scanDestination(row interface{ Scan(...any) error }) (Destination, error) {
	var d Destination
	err := row.Scan(&d.Kind, &d.URL, &d.HeaderName, &d.Region, &d.Bucket, &d.Prefix, &d.AccessKeyID, &d.LastDeliveredAt, &d.LastError, &d.FailingSince, &d.cursor, &d.attempts, &d.TeamID, &d.IncludeFlows, &d.flowCursor)
	return d, err
}

// List returns the team's destinations with their delivery status (audit.read).
func (s *Service) List(ctx context.Context, account, team string) ([]Destination, error) {
	out := []Destination{}
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		out = []Destination{}
		if err := authorizeTx(ctx, tx, account, team, teams.PermissionAuditRead); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+destinationColumns+`,
 CASE WHEN d.include_flows THEN (SELECT count(*) FROM flow_events f WHERE f.workspace_id='team:'||d.team_id AND f.final_sequence>d.flow_cursor) ELSE 0 END
 FROM audit_stream_destinations d WHERE team_id=$1 ORDER BY kind`, team)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d Destination
			if err := rows.Scan(&d.Kind, &d.URL, &d.HeaderName, &d.Region, &d.Bucket, &d.Prefix, &d.AccessKeyID, &d.LastDeliveredAt, &d.LastError, &d.FailingSince, &d.cursor, &d.attempts, &d.TeamID, &d.IncludeFlows, &d.flowCursor, &d.FlowsPending); err != nil {
				return err
			}
			out = append(out, d)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for i := range out {
			waiting := audit.Read{Above: out[i].cursor}
			waiting.InWorkspace("team:" + team)
			n, err := waiting.CountTx(ctx, tx, math.MaxInt64)
			if err != nil {
				return err
			}
			out[i].Pending = int(n)
		}
		return nil
	})
	return out, err
}

var (
	headerName = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	region     = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
	bucket     = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	prefix     = regexp.MustCompile(`^[A-Za-z0-9!_.*'()/-]{0,256}$`)
	accessKey  = regexp.MustCompile(`^[A-Za-z0-9+/=_.-]{1,128}$`)
)

// validURL accepts an https URL whose host is a name or a public IP literal.
func validURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || len(raw) > 2048 {
		return false
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil {
		return publicdial.PublicIP(ip)
	}
	return strings.Contains(u.Hostname(), ".") && !strings.HasSuffix(u.Hostname(), ".internal") && u.Hostname() != "localhost"
}

func (in Input) validate(kind string, creating bool) bool {
	if !validURL(in.URL) || len(in.HeaderValue) > 4096 || len(in.SecretAccessKey) > 256 {
		return false
	}
	switch kind {
	case "https":
		if in.HeaderName == "" {
			return in.HeaderValue == ""
		}
		reserved := map[string]bool{"host": true, "content-type": true, "content-length": true, "pb-signature": true, "user-agent": true}
		return headerName.MatchString(in.HeaderName) && !reserved[strings.ToLower(in.HeaderName)] && (in.HeaderValue != "" || !creating)
	case "s3":
		return region.MatchString(in.Region) && bucket.MatchString(in.Bucket) && prefix.MatchString(in.Prefix) &&
			accessKey.MatchString(in.AccessKeyID) && (in.SecretAccessKey != "" || !creating)
	}
	return false
}

// Configure creates or replaces the team's destination of one kind (audit.stream). A new stream
// starts at the end of the audit log; turning include_flows on starts flows at the end of the
// workspace's flow log (no replay), and leaving it on keeps the flow cursor. An HTTPS destination gets a signing secret, returned once.
func (s *Service) Configure(ctx context.Context, account, team, kind string, in Input) (Destination, error) {
	if s.key == "" {
		return Destination{}, ErrNoKey
	}
	// Read before the transaction: inside it, every audit write in between would conflict with it.
	latest, err := s.log.Latest(ctx)
	if err != nil {
		return Destination{}, err
	}
	var out Destination
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := authorizeTx(ctx, tx, account, team, teams.PermissionAuditStream); err != nil {
			return err
		}
		var stored []byte
		var storedURL string
		err := tx.QueryRow(ctx, `SELECT secrets,url FROM audit_stream_destinations WHERE team_id=$1 AND kind=$2 FOR UPDATE`, team, kind).Scan(&stored, &storedURL)
		creating := errors.Is(err, pgx.ErrNoRows)
		if err != nil && !creating {
			return err
		}
		if !in.validate(kind, creating) {
			return ErrInvalid
		}
		var sec Secrets
		if !creating {
			plain, err := secrets.Decrypt(s.key, stored)
			if err != nil {
				return err
			}
			if err = json.Unmarshal([]byte(plain), &sec); err != nil {
				return err
			}
		}
		if kind == "https" && sec.SigningSecret == "" {
			raw := make([]byte, 32)
			if _, err := rand.Read(raw); err != nil {
				return err
			}
			sec.SigningSecret = "pbsig_" + base64.RawURLEncoding.EncodeToString(raw)
			out.SigningSecret = sec.SigningSecret
		}
		keepsSecret := in.HeaderName != "" && in.HeaderValue == "" && sec.HeaderValue != "" || kind == "s3" && in.SecretAccessKey == ""
		if !creating && keepsSecret && !secrets.SameHost(storedURL, in.URL) {
			return secrets.ErrAddressChanged
		}
		if in.HeaderValue != "" || in.HeaderName == "" {
			sec.HeaderValue = in.HeaderValue
		}
		if in.SecretAccessKey != "" {
			sec.SecretAccessKey = in.SecretAccessKey
		}
		if in.HeaderName != "" && sec.HeaderValue == "" {
			return ErrInvalid // a header added on edit needs its value
		}
		plain, _ := json.Marshal(sec)
		sealed, err := secrets.Encrypt(s.key, string(plain))
		if err != nil {
			return err
		}
		var flowsLatest int64
		if in.IncludeFlows {
			// Seeded from settled rows only, as the worker reads them: a row whose sequence was allocated before a
			// seeded one but committed after it is still unsettled here, so it lies after the cursor and is sent.
			// The cost is up to settle of rows from just before flows were turned on.
			if err = tx.QueryRow(ctx, `SELECT coalesce(max(final_sequence),0) FROM flow_events WHERE workspace_id='team:'||$1 AND finalized_at<now()-make_interval(secs=>$2)`, team, settle.Seconds()).Scan(&flowsLatest); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, `INSERT INTO audit_stream_destinations(team_id,kind,url,header_name,region,bucket,prefix,access_key_id,secrets,cursor_sequence,include_flows,flow_cursor)
 VALUES($1,$2,$3,NULLIF($4,''),NULLIF($5,''),NULLIF($6,''),NULLIF($7,''),NULLIF($8,''),$9,$10,$11,$12)
 ON CONFLICT(team_id,kind) DO UPDATE SET url=EXCLUDED.url,header_name=EXCLUDED.header_name,region=EXCLUDED.region,bucket=EXCLUDED.bucket,
 prefix=EXCLUDED.prefix,access_key_id=EXCLUDED.access_key_id,secrets=EXCLUDED.secrets,include_flows=EXCLUDED.include_flows,
 flow_cursor=CASE WHEN audit_stream_destinations.include_flows AND EXCLUDED.include_flows THEN audit_stream_destinations.flow_cursor ELSE EXCLUDED.flow_cursor END,
 next_attempt_at=now(),attempts=0,last_error=NULL,failing_since=NULL,alerted_at=NULL`,
			team, kind, in.URL, in.HeaderName, in.Region, in.Bucket, in.Prefix, in.AccessKeyID, sealed, latest, in.IncludeFlows, flowsLatest); err != nil {
			return err
		}
		secret := out.SigningSecret
		if out, err = scanDestination(tx.QueryRow(ctx, `SELECT `+destinationColumns+` FROM audit_stream_destinations WHERE team_id=$1 AND kind=$2`, team, kind)); err != nil {
			return err
		}
		out.SigningSecret = secret
		return teams.AuditDirectoryChangeTx(ctx, tx, account, team, "activity_stream_configured", map[string]any{"resource_kind": kind})
	})
	return out, err
}

// Remove deletes the team's destination of one kind (audit.stream).
func (s *Service) Remove(ctx context.Context, account, team, kind string) error {
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := authorizeTx(ctx, tx, account, team, teams.PermissionAuditStream); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM audit_stream_destinations WHERE team_id=$1 AND kind=$2`, team, kind)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return teams.AuditDirectoryChangeTx(ctx, tx, account, team, "activity_stream_removed", map[string]any{"resource_kind": kind})
	})
}

// Test sends one test event to the destination now and reports the result.
func (s *Service) Test(ctx context.Context, account, team, kind string) error {
	var d Destination
	var sec Secrets
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := authorizeTx(ctx, tx, account, team, teams.PermissionAuditStream); err != nil {
			return err
		}
		var err error
		d, sec, err = s.loadTx(ctx, tx, team, kind)
		return err
	})
	if err != nil {
		return err
	}
	now := s.now()
	event := map[string]any{"log": logAudit, "id": "test_" + now.UTC().Format("20060102T150405"), "occurred_at": now.UTC(), "workspace": "team:" + team,
		"action": "team.activity_stream_test", "actor": map[string]any{"kind": "user", "id": account}, "target": map[string]any{"kind": "team", "id": team},
		"result": "success", "details": map[string]any{}}
	line, _ := json.Marshal(event)
	return s.send(ctx, d, sec, append(line, '\n'), logAudit, 0, 0, now)
}

func (s *Service) loadTx(ctx context.Context, tx *db.Tx, team, kind string) (Destination, Secrets, error) {
	var sec Secrets
	var sealed []byte
	row := tx.QueryRow(ctx, `SELECT `+destinationColumns+`,secrets FROM audit_stream_destinations WHERE team_id=$1 AND kind=$2`, team, kind)
	var d Destination
	err := row.Scan(&d.Kind, &d.URL, &d.HeaderName, &d.Region, &d.Bucket, &d.Prefix, &d.AccessKeyID, &d.LastDeliveredAt, &d.LastError, &d.FailingSince, &d.cursor, &d.attempts, &d.TeamID, &d.IncludeFlows, &d.flowCursor, &sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, sec, ErrNotFound
	}
	if err != nil {
		return d, sec, err
	}
	plain, err := secrets.Decrypt(s.key, sealed)
	if err != nil {
		return d, sec, err
	}
	return d, sec, json.Unmarshal([]byte(plain), &sec)
}

// The two logs a destination carries; every NDJSON line names its log in "log".
const (
	logAudit = "audit"
	logFlow  = "flow"
)

func (s *Service) send(ctx context.Context, d Destination, sec Secrets, body []byte, log string, first, last int64, now time.Time) error {
	client := s.client()
	if d.Kind == "s3" {
		key := objectKey(d.Prefix, "team:"+d.TeamID, log, now, first, last)
		if first == 0 {
			key = objectKey(d.Prefix, "team:"+d.TeamID, log, now, now.Unix(), 0)
		}
		return sendS3(ctx, client, d, sec, body, key, now)
	}
	return sendHTTPS(ctx, client, d, sec, body, now)
}

// record writes a streaming event to the team audit log as the system.
func record(ctx context.Context, tx *db.Tx, team, action string, metadata map[string]any) error {
	return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorType: audit.ActorSystem, EventType: "team." + action, ResourceType: "team", ResourceID: team, Metadata: metadata})
}
