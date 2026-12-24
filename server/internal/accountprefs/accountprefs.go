// Package accountprefs owns an account's preferences: its display name and default file transfer mode.
package accountprefs

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// File transfer modes (PLAN 3b): Automatic is bounded and may use Paperboat-hosted relays;
// Unlimited is unbounded and only uses direct paths and self-hosted relays.
const (
	TransferModeAutomatic = "automatic"
	TransferModeUnlimited = "unlimited"
)

var (
	ErrInvalid = errors.New("preference value is invalid")
	// ErrInvalidName: a display name is empty, too long, or holds control characters.
	ErrInvalidName = errors.New("display name is invalid")
	ErrNotFound    = errors.New("account not found")
	// ErrNoTransferMode: this server offers no choice of transfer mode (UseOwnRelays).
	ErrNoTransferMode = errors.New("this server has no file transfer mode to choose")
)

type Preferences struct {
	FileTransferMode string `json:"file_transfer_mode"`
	// ENVNamesListable: commands on the account's machines may list the names (never values) of its personal ENV.
	ENVNamesListable bool `json:"env_names_listable"`
}

// MaxDisplayNameLength bounds a display name in characters.
const MaxDisplayNameLength = 64

// Update is a partial change; a nil field keeps its value.
type Update struct {
	DisplayName      *string `json:"display_name"`
	FileTransferMode *string `json:"file_transfer_mode"`
	ENVNamesListable *bool   `json:"env_names_listable"`
}

type Service struct {
	db        *db.DB
	ownRelays bool
}

func New(store *db.DB) *Service { return &Service{db: store} }

// UseOwnRelays: every relay belongs to whoever runs the server, so transfers are always Unlimited.
func (s *Service) UseOwnRelays() { s.ownRelays = true }

func (s *Service) Get(ctx context.Context, accountID string) (Preferences, error) {
	var out Preferences
	err := s.db.SQL().QueryRowContext(ctx, `SELECT file_transfer_mode,env_names_listable FROM paperboat.users WHERE id=$1`, accountID).Scan(&out.FileTransferMode, &out.ENVNamesListable)
	if errors.Is(err, sql.ErrNoRows) {
		return Preferences{}, ErrNotFound
	}
	if s.ownRelays {
		out.FileTransferMode = TransferModeUnlimited
	}
	return out, err
}

func (s *Service) Set(ctx context.Context, accountID string, update Update) (Preferences, error) {
	if s.ownRelays && update.FileTransferMode != nil {
		return Preferences{}, ErrNoTransferMode
	}
	if mode := update.FileTransferMode; mode != nil && *mode != TransferModeAutomatic && *mode != TransferModeUnlimited {
		return Preferences{}, ErrInvalid
	}
	if update.DisplayName != nil {
		name := strings.TrimSpace(*update.DisplayName)
		if !ValidDisplayName(name) {
			return Preferences{}, ErrInvalidName
		}
		update.DisplayName = &name
	}
	if update.FileTransferMode != nil || update.ENVNamesListable != nil || update.DisplayName != nil {
		result, err := s.db.SQL().ExecContext(ctx, `UPDATE paperboat.users SET file_transfer_mode=coalesce($2,file_transfer_mode),env_names_listable=coalesce($3,env_names_listable),display_name=coalesce($4,display_name),updated_at=CASE WHEN $4::text IS NULL THEN updated_at ELSE now() END WHERE id=$1`, accountID, update.FileTransferMode, update.ENVNamesListable, update.DisplayName)
		if err != nil {
			return Preferences{}, err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			if err != nil {
				return Preferences{}, err
			}
			return Preferences{}, ErrNotFound
		}
	}
	return s.Get(ctx, accountID)
}

// ValidDisplayName reports whether name is 1 to MaxDisplayNameLength characters of trimmed, printable UTF-8.
func ValidDisplayName(name string) bool {
	if name == "" || name != strings.TrimSpace(name) || !utf8.ValidString(name) || utf8.RuneCountInString(name) > MaxDisplayNameLength {
		return false
	}
	return strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) < 0
}
