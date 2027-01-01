package adminapi

import (
	"errors"
	"path/filepath"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

const maxKeepAwakeReason = 200

// Validate bounds a keep-awake request.
func (a KeepAwakeArgs) Validate() error {
	if a.Version < 0 {
		return errors.New("the keep-awake policy version cannot be negative")
	}
	if len(a.Reason) > maxKeepAwakeReason || strings.ContainsAny(a.Reason, "\x00\r\n") {
		return errors.New("the keep-awake reason must be one line of at most 200 bytes")
	}
	return nil
}

// Validate bounds an authorized-keys request; paperboatd verifies the token itself (auth.VerifiedCASet) before using it.
func (a SSHAuthorizedKeysArgs) Validate() error {
	if len(a.Signed) > wire.MaxCASetTokenBytes {
		return errors.New("the managed SSH CA set is too large")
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

// Validate takes an account id the server could have signed (wire.ValidAccountID).
func (a BindOwnerArgs) Validate() error {
	if !wire.ValidAccountID(a.AccountID) {
		return errors.New("name the Paperboat account that owns this machine")
	}
	if a.Email == "" || len(a.Email) > 320 || strings.ContainsAny(a.Email, "\r\n\x00") {
		return errors.New("name the email of the account that signed in")
	}
	if a.AccessToken == "" || len(a.AccessToken) > 4<<10 || strings.ContainsAny(a.AccessToken, " \t\r\n\x00") {
		return errors.New("bind-owner needs the access token of the login user's sign-in")
	}
	if a.Issuer == "" || len(a.Issuer) > 2048 || strings.ContainsAny(a.Issuer, " \t\r\n\x00") {
		return errors.New("bind-owner needs the server the login user signed in to")
	}
	if a.MachineID != "" && !wire.ValidAccountID(a.MachineID) {
		return errors.New("bind-owner names no valid machine")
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

// Validate bounds a set-route request: empty clears the route, anything else is a route name.
func (a SetRouteArgs) Validate() error {
	if a.Route != "" && !httptransport.ValidRoute(a.Route) {
		return errors.New("the route must be lowercase letters, digits and dashes")
	}
	return nil
}

// Validate takes one plain address: the address checks themselves are lanscan's.
func (a LANOpenArgs) Validate() error {
	named := 0
	for _, set := range []bool{a.TCP.IsValid(), a.UDP.IsValid(), a.Wake.IsValid()} {
		if set {
			named++
		}
	}
	if named != 1 {
		return errors.New("name one address to connect to, or one to wake")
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
