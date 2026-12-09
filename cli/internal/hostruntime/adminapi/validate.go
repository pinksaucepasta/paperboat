package adminapi

import (
	"errors"
	"strings"

	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

const maxKeepAwakeReason = 200

// Validate bounds a keep-awake request.
func (a KeepAwakeArgs) Validate() error {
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

// Validate takes an account id the server could have signed (wire.ValidAccountID).
func (a BindOwnerArgs) Validate() error {
	if !wire.ValidAccountID(a.AccountID) {
		return errors.New("name the Paperboat account that owns this machine")
	}
	if a.Email == "" || len(a.Email) > 320 || strings.ContainsAny(a.Email, "\r\n\x00") {
		return errors.New("name the email of the account the administrator confirmed")
	}
	if a.AccessToken == "" || len(a.AccessToken) > 4<<10 || strings.ContainsAny(a.AccessToken, " \t\r\n\x00") {
		return errors.New("bind-owner needs the access token of the administrator's sign-in")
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
