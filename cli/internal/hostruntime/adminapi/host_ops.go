package adminapi

import (
	"errors"

	"golang.org/x/crypto/ssh"
)

// Operations the host child (login user) asks paperboatd for, and the update settings (L9 decision after P6).
const (
	OpKeepAwake         Op = "keep-awake"          // the host child hands over the availability policy it resolved
	OpSSHAuthorizedKeys Op = "ssh-authorized-keys" // PaperboatSshd's authorized keys (Windows; Unix answers unavailable)
	OpUpdateSettings    Op = "update-settings"     // automatic updates on/off and the maintenance time
)

const (
	maxKeepAwakeReason   = 200
	maxSSHAuthorizedKeys = 64
	maxSSHAuthorizedKey  = 8 << 10
	maxSSHRevoked        = 4096
)

type KeepAwakeArgs struct {
	On     bool   `json:"on"`
	Reason string `json:"reason,omitempty"`
}

type UpdateSettingsArgs struct {
	Enabled   *bool  `json:"enabled,omitempty"`
	LocalTime string `json:"local_time,omitempty"`
}

// SSHAuthorizedKeysArgs carries the user CA keys, the principal and the revoked key ids for PaperboatSshd.
type SSHAuthorizedKeysArgs struct {
	Keys      []string `json:"keys"`
	Principal string   `json:"principal"`
	Revoked   []string `json:"revoked,omitempty"`
}

// Validate bounds the request and checks every key parses as an SSH public key before paperboatd writes it into a
// file only SYSTEM and Administrators may change.
func (a SSHAuthorizedKeysArgs) Validate() error {
	if len(a.Keys) > maxSSHAuthorizedKeys || len(a.Revoked) > maxSSHRevoked || a.Principal == "" || len(a.Principal) > 256 {
		return errors.New("invalid authorized keys request")
	}
	for _, key := range a.Keys {
		if len(key) > maxSSHAuthorizedKey {
			return errors.New("invalid authorized keys request: a key is too long")
		}
		if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key)); err != nil {
			return errors.New("invalid authorized keys request: a key is not an SSH public key")
		}
	}
	return nil
}
