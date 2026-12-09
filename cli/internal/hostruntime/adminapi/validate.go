package adminapi

import (
	"errors"
	"path/filepath"
	"strings"

	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
	"golang.org/x/crypto/ssh"
)

const (
	maxKeepAwakeReason = 200
	maxAuthorizedKey   = 8 << 10
)

// Validate bounds a keep-awake request.
func (a KeepAwakeArgs) Validate() error {
	if len(a.Reason) > maxKeepAwakeReason || strings.ContainsAny(a.Reason, "\x00\r\n") {
		return errors.New("the keep-awake reason must be one line of at most 200 bytes")
	}
	return nil
}

// Validate bounds an authorized-keys request: at most wire.MaxUserCAs user CA keys, each one ed25519 public key with
// no options; the principal is the server's machine principal (required when there are keys); every revoked key ID
// is one the server issues. The revoked IDs have no count cap (MaxMessage bounds them).
func (a SSHAuthorizedKeysArgs) Validate() error {
	if len(a.Keys) > wire.MaxUserCAs {
		return errors.New("too many user CA keys")
	}
	for _, key := range a.Keys {
		if len(key) > maxAuthorizedKey || strings.ContainsAny(key, "\x00\r\n") {
			return errors.New("an authorized key is too long or spans lines")
		}
		parsed, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(key))
		if err != nil || len(rest) != 0 || len(options) != 0 || parsed.Type() != ssh.KeyAlgoED25519 {
			return errors.New("an authorized key is not one ed25519 public key without options")
		}
	}
	if (len(a.Keys) > 0 || a.Principal != "") && !wire.ValidCAPrincipal(a.Principal) {
		return errors.New("the SSH principal is not a machine principal")
	}
	for _, id := range a.RevokedKeyIDs {
		if !wire.ValidRevokedKeyID(id) {
			return errors.New("a revoked key ID is not one the server issues")
		}
	}
	return nil
}

// Validate takes only a clean absolute local path: never a URL, never anything left to resolve.
func (a UpdateFromArgs) Validate() error {
	if len(a.Path) == 0 || len(a.Path) > 4096 || strings.ContainsAny(a.Path, "\x00\r\n") || strings.Contains(a.Path, "://") ||
		!filepath.IsAbs(a.Path) || filepath.Clean(a.Path) != a.Path {
		return errors.New("the release file must be a clean absolute local path")
	}
	return nil
}

// Validate bounds an update-settings request (shape only; rootupdate checks the time's meaning).
func (a UpdateSettingsArgs) Validate() error {
	if a.Enabled == nil && a.LocalTime == "" {
		return errors.New("update settings change nothing")
	}
	if a.LocalTime != "" && (len(a.LocalTime) != 5 || a.LocalTime[2] != ':' || !digits(a.LocalTime[:2]) || !digits(a.LocalTime[3:])) {
		return errors.New("the maintenance time must be HH:MM")
	}
	return nil
}

func digits(value string) bool {
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return value != ""
}
