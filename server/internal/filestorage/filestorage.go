// Package filestorage is where the server keeps support files and, without plans, recordings and files that wait: a setting of the
// admin panel (ownstorage.Setting). Nothing is copied, deleted or marked when the place changes, so changing back opens what
// was stored there again.
package filestorage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/ownstorage"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/server/internal/serversettings"
	"github.com/pinksaucepasta/paperboat/server/internal/teambucket"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// ErrKeyNeeded means: the stored secret key must not go to another host.
var ErrKeyNeeded = errors.New("another S3 storage needs its secret key")

// Invalid says what cannot be used.
type Invalid string

func (e Invalid) Error() string { return string(e) }

// LeftError means: what is in the old place cannot be opened in the new one, and the admin did not say that this is meant.
type LeftError struct {
	Recordings, Files, SupportFiles int
	// Deletions still wait in the old place. The change tries them first, once nothing else keeps it from going on.
	Deletions int
}

func (e *LeftError) Error() string {
	var parts, said []string
	for _, p := range []struct {
		n         int
		one, many string
	}{{e.Recordings, "recording", "recordings"}, {e.Files, "waiting file", "waiting files"}, {e.SupportFiles, "support file", "support files"}} {
		if p.n == 1 {
			parts = append(parts, "1 "+p.one)
		} else if p.n > 1 {
			parts = append(parts, grouped(p.n)+" "+p.many)
		}
	}
	if n := len(parts); n > 0 {
		are, them, they := "are", "them", "they"
		if e.Recordings+e.Files+e.SupportFiles == 1 {
			are, them, they = "is", "it", "it"
		}
		list := parts[n-1]
		if n > 1 {
			list = strings.Join(parts[:n-1], ", ") + " and " + list
		}
		said = append(said, fmt.Sprintf("%s %s in the old storage. Copy %s to the new one first, or %s can't be opened.", list, are, them, they))
	}
	if tried := len(parts) == 0; tried && e.Deletions == 1 {
		said = append(said, "1 deletion could not be carried out in the old storage. If you go on, its files stay there.")
	} else if tried && e.Deletions > 1 {
		said = append(said, grouped(e.Deletions)+" deletions could not be carried out in the old storage. If you go on, their files stay there.")
	} else if e.Deletions == 1 {
		said = append(said, "1 deletion still waits in the old storage. It is carried out before the change if the storage allows it, else its files stay there.")
	} else if e.Deletions > 1 {
		said = append(said, grouped(e.Deletions)+" deletions still wait in the old storage. They are carried out before the change if the storage allows it, else their files stay there.")
	}
	return strings.Join(said, " ")
}

// grouped is 2310 as "2,310".
func grouped(n int) string {
	digits := strconv.Itoa(n)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return digits
}

// Where the files are.
const (
	None = "none"
	Here = "here" // the storage pbh runs beside the server
	S3   = "s3"
)

// Settings are what the admin panel shows: never the secret key.
type Settings struct {
	Place string `json:"place"`
	// HasHere: pbh runs a storage beside the server, which can be chosen.
	HasHere   bool   `json:"has_here"`
	Endpoint  string `json:"endpoint,omitempty"`
	Region    string `json:"region,omitempty"`
	Bucket    string `json:"bucket,omitempty"`
	PathStyle bool   `json:"path_style,omitempty"`
	AccessKey string `json:"access_key,omitempty"`
	// KeyLost: see ownstorage.ErrKeyLost. No file is stored or opened until the key is entered again.
	KeyLost bool `json:"key_lost,omitempty"`
}

// Input is what an admin sets. An empty SecretKey keeps the stored one.
type Input struct {
	Place     string `json:"place"`
	Endpoint  string `json:"endpoint"`
	Region    string `json:"region"`
	Bucket    string `json:"bucket"`
	PathStyle bool   `json:"path_style"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key"`
	// LeaveFiles confirms that what is in the old place cannot be opened in the new one.
	LeaveFiles bool `json:"leave_files"`
	// given, when set, runs in the transaction that changes the place (UseMachine).
	given func(context.Context, *db.Tx) error
}

// Service sets the place. Origins are the pages that read recordings straight from the storage, empty on a server with plans, which
// keeps none there.
type Service struct {
	Storage *ownstorage.Storage
	Origins []string
	Logger  *slog.Logger
}

func (s *Service) read(ctx context.Context, q serversettings.Queryer) (Settings, *ownstorage.Place, error) {
	out := Settings{Place: None, HasHere: s.Storage.Here != nil}
	set, err := s.Storage.Set(ctx, q)
	if errors.Is(err, ownstorage.ErrKeyLost) {
		out.KeyLost, err = true, nil
	}
	switch {
	case err != nil:
		return out, nil, err
	case set != nil:
		out.Place, out.Endpoint, out.Region, out.Bucket, out.PathStyle, out.AccessKey = S3, set.Endpoint, set.Region, set.Bucket, set.PathStyle, set.AccessKey
	case out.HasHere:
		out.Place = Here
	}
	return out, set, nil
}

// Read is the place that holds now.
func (s *Service) Read(ctx context.Context) (Settings, error) {
	out, _, err := s.read(ctx, s.Storage.DB.Pool())
	return out, err
}

func (in Input) clean(hasHere bool) (Input, error) {
	for _, v := range []*string{&in.Endpoint, &in.Region, &in.Bucket, &in.AccessKey, &in.SecretKey} {
		*v = strings.TrimSpace(*v)
	}
	if in.Place == Here {
		if !hasHere {
			return in, Invalid("There is no file storage on the server's machine.")
		}
		return Input{Place: Here, LeaveFiles: in.LeaveFiles}, nil
	}
	name := func(v string, least, most int) bool {
		return len(v) >= least && len(v) <= most && !strings.ContainsFunc(v, func(r rune) bool { return r == '/' || unicode.IsSpace(r) || unicode.IsControl(r) })
	}
	in.Endpoint = strings.TrimRight(in.Endpoint, "/")
	u, err := url.Parse(in.Endpoint)
	switch {
	case in.Place != S3:
		return in, Invalid("Choose where files are stored.")
	case err != nil || len(in.Endpoint) > 300 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "":
		return in, Invalid("The S3 address must be like https://s3.eu-central-1.example.com, without a path.")
	case !name(in.Region, 1, 128):
		return in, Invalid("Enter the region the bucket is in.")
	case !name(in.Bucket, 3, 63):
		return in, Invalid("Enter the name of the bucket.")
	case !name(in.AccessKey, 3, 512):
		return in, Invalid("Enter the access key ID.")
	case in.SecretKey != "" && !name(strings.ReplaceAll(in.SecretKey, "/", ""), 1, 1024):
		return in, Invalid("This secret key cannot be used.")
	}
	return in, nil
}

// next is the place in asks for, with its key.
func (s *Service) next(in Input, set *ownstorage.Place) (ownstorage.Place, error) {
	if in.Place == Here {
		return *s.Storage.Here, nil
	}
	if in.SecretKey == "" {
		if set == nil || !secrets.SameHost(set.Endpoint, in.Endpoint) {
			return ownstorage.Place{}, ErrKeyNeeded
		}
		if set.SecretKey == "" {
			return ownstorage.Place{}, ownstorage.ErrKeyLost
		}
		in.SecretKey = set.SecretKey
	}
	return ownstorage.Place{Endpoint: in.Endpoint, Region: in.Region, Bucket: in.Bucket, PathStyle: in.PathStyle, AccessKey: in.AccessKey, SecretKey: in.SecretKey,
		Machine: in.given != nil || set != nil && set.Machine && set.Endpoint == in.Endpoint}, nil
}

// Save changes the place or its keys for admin, once a small file was written there, read back and deleted (else a
// *teambucket.ProbeError). The next use in every server process goes to it.
func (s *Service) Save(ctx context.Context, admin string, in Input) (Settings, error) {
	in, err := in.clean(s.Storage.Here != nil)
	if err != nil {
		return Settings{}, err
	}
	_, set, err := s.read(ctx, s.Storage.DB.Pool())
	if err != nil {
		return Settings{}, err
	}
	place, err := s.next(in, set)
	if err != nil {
		return Settings{}, err
	}
	store, err := teambucket.OpenServer(ctx, place, s.Storage.Client(place), "")
	if err != nil {
		return Settings{}, err
	}
	if err = store.Probe(ctx); err != nil {
		return Settings{}, err
	}
	if err := s.drain(ctx, set, place, in); err != nil {
		return Settings{}, err
	}
	var out Settings
	err = s.Storage.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := in.allowedTx(ctx, tx); err != nil {
			return err
		}
		before, set, err := s.read(ctx, tx)
		if err != nil {
			return err
		}
		old := set
		if old == nil {
			old = s.Storage.Here
		}
		if old == nil || !old.Same(place) {
			left, err := s.leftTx(ctx, tx)
			if err != nil {
				return err
			}
			if left != (LeftError{}) && !in.LeaveFiles {
				return &left
			}
			if err := restartUploadsTx(ctx, tx); err != nil {
				return err
			}
		}
		if in.Place == Here {
			err = serversettings.RemoveTx(ctx, tx, ownstorage.Setting)
		} else {
			err = serversettings.SetTx(ctx, tx, ownstorage.Setting, place, []byte(place.SecretKey), admin)
		}
		if err != nil {
			return err
		}
		if before.Place == None && s.keepsFiles() {
			// Machines stopped asking while there was no storage; their recording policy's notice makes them ask again.
			if _, err := tx.Exec(ctx, `SELECT paperboat.publish_machine_topic(coalesce((SELECT array_agg(id) FROM user_machines WHERE deleted_at IS NULL AND revoked_at IS NULL), '{}'::text[]), 'recording_policy')`); err != nil {
				return err
			}
		}
		if out, _, err = s.read(ctx, tx); err != nil {
			return err
		}
		changes := differences(before, out)
		if in.SecretKey != "" {
			changes = append(changes, audit.Change{Field: "secret_key", After: "changed"})
		}
		actor := audit.ActorAdmin
		if admin == "" { // pbh on the server's machine
			actor = audit.ActorSystem
		}
		return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: admin, ActorType: actor, EventType: "file_storage.changed",
			ResourceType: "file_storage", ResourceID: "file-storage", Changes: changes})
	})
	if err != nil {
		return Settings{}, err
	}
	if len(s.Origins) > 0 {
		if err := store.AllowBrowsers(ctx, s.Origins); err != nil {
			s.Logger.Warn(BrowsersRefused, "error", err)
		}
	}
	return out, nil
}

// UseMachine changes to the storage pbh runs on another machine (Storage.MachineEndpoint). Files stay where they are: the storage beside the server was
// taken away before a machine could get one.
func (s *Service) UseMachine(ctx context.Context, admin string, keys installation.StorageKeys, given func(context.Context, *db.Tx) error) error {
	endpoint := s.Storage.MachineEndpoint
	_, err := s.Save(ctx, admin, Input{Place: S3, Endpoint: endpoint, Region: keys.Region, Bucket: keys.Bucket, PathStyle: true,
		AccessKey: keys.AccessKey, SecretKey: keys.SecretKey, LeaveFiles: true, given: given})
	var invalid Invalid
	var probe *teambucket.ProbeError
	if errors.As(err, &invalid) || errors.As(err, &probe) {
		return &selfhost.JoinError{Code: "join_storage", Message: fmt.Sprintf("Paperboat can’t use the file storage at %s yet: %s", endpoint, err)}
	}
	return err
}

// allowedTx begins a change of the place: one at a time, and only when in.given allows it.
func (in Input) allowedTx(ctx context.Context, tx *db.Tx) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('file-storage',0))`); err != nil || in.given == nil {
		return err
	}
	return in.given(ctx, tx)
}

var errMayChange = errors.New("the file storage may change") // rolls the check of drain back

// drain carries out the deletions that wait in the place set (nil: Here) when next is another one, unless the change is refused
// whatever becomes of them: a refused change deletes nothing. Save counts what it could not carry out.
func (s *Service) drain(ctx context.Context, set *ownstorage.Place, next ownstorage.Place, in Input) error {
	old := set
	if old == nil {
		old = s.Storage.Here
	}
	if old == nil || old.Same(next) || old.SecretKey == "" || !s.keepsFiles() {
		return nil
	}
	if err := s.Storage.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := in.allowedTx(ctx, tx); err != nil {
			return err
		}
		left, err := s.leftTx(ctx, tx)
		if err != nil {
			return err
		}
		if left != (LeftError{Deletions: left.Deletions}) && !in.LeaveFiles {
			return &left
		}
		return errMayChange
	}); !errors.Is(err, errMayChange) {
		return err
	}
	store, err := teambucket.OpenServer(ctx, *old, s.Storage.Client(*old), "")
	if err == nil {
		err = teambucket.Drain(ctx, s.Storage.DB, store)
	}
	if err != nil {
		s.Logger.Warn("not every waiting deletion was carried out in the old file storage", "error", err)
	}
	return nil
}

// keepsFiles: workspaces keep recordings and waiting files here (a server without plans), not only support files.
func (s *Service) keepsFiles() bool { return len(s.Origins) > 0 }

// waitingFiles are the rows of team_inbox_requests whose files are, or are on their way, in the server's storage.
const waitingFiles = `stored_prefix IS NOT NULL AND stored_prefix||'/'=paperboat.workspace_folder(team_id) AND stored_deleted_at IS NULL AND status IN('pending','approved','consumed') AND expires_at>now()`

// leftTx counts what stays in the present place.
func (s *Service) leftTx(ctx context.Context, tx *db.Tx) (left LeftError, err error) {
	if s.keepsFiles() {
		if err := teambucket.QueueEnded(ctx, tx); err != nil {
			return left, err
		}
	}
	if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM session_recordings WHERE archive_on_server AND archived_segments>0),
 (SELECT coalesce(sum(coalesce(file_count,1)),0) FROM team_inbox_requests WHERE stored_uploaded AND `+waitingFiles+`),
 (SELECT count(*) FROM diagnostic_upload_intents WHERE state='uploaded'),
 (SELECT count(*) FROM storage_cleanup WHERE $1)`, s.keepsFiles()).Scan(&left.Recordings, &left.Files, &left.SupportFiles, &left.Deletions); err != nil {
		return left, fmt.Errorf("count what is in the file storage: %w", err)
	}
	return left, nil
}

// restartUploadsTx has every upload that is not finished start again in the new place.
func restartUploadsTx(ctx context.Context, tx *db.Tx) error {
	if _, err := tx.Exec(ctx, `UPDATE session_recordings SET archive_restart=true WHERE archive_on_server AND (state='recording' OR state='ended' AND archived_segments<segments)`); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE team_inbox_requests SET stored_restart=true WHERE NOT stored_uploaded AND `+waitingFiles)
	return err
}

// BrowsersRefused is logged when AllowBrowsers fails.
const BrowsersRefused = "the file storage does not allow the console's browser requests; recordings do not play in the console until its CORS rules do"

// AllowBrowsers has the current place let the console's pages read recordings. A worker repeats it: the storage may start after
// the server.
func (s *Service) AllowBrowsers(ctx context.Context) error {
	if len(s.Origins) == 0 {
		return nil
	}
	place, err := s.Storage.Current(ctx, s.Storage.DB.Pool())
	if err != nil || place == nil {
		return err
	}
	store, err := teambucket.OpenServer(ctx, *place, s.Storage.Client(*place), "")
	if err != nil {
		return err
	}
	return store.AllowBrowsers(ctx, s.Origins)
}

func differences(before, after Settings) (out []audit.Change) {
	for _, c := range []audit.Change{
		{Field: "place", Before: before.Place, After: after.Place},
		{Field: "endpoint", Before: before.Endpoint, After: after.Endpoint},
		{Field: "region", Before: before.Region, After: after.Region},
		{Field: "bucket", Before: before.Bucket, After: after.Bucket},
		{Field: "path_style", Before: strconv.FormatBool(before.PathStyle), After: strconv.FormatBool(after.PathStyle)},
	} {
		if c.Before != c.After {
			out = append(out, c)
		}
	}
	if before.AccessKey != after.AccessKey {
		out = append(out, audit.Change{Field: "access_key", After: "changed"})
	}
	return out
}
