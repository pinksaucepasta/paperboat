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

// Validate takes a server account id: 1-128 letters, digits, '_' or '-'.
func (a BindOwnerArgs) Validate() error {
	valid := a.AccountID != "" && len(a.AccountID) <= 128
	for _, r := range a.AccountID {
		valid = valid && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	}
	if !valid {
		return errors.New("name the Paperboat account that owns this machine")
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
