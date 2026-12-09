package adminapi

import (
	"context"
	"errors"
)

// Stubs for P4 (admin socket owner), the same as P2's stub_l9_p2.go. Removed at integration.

// Call sends one request to paperboatd (P4).
func Call(ctx context.Context, request Request) (Response, error) {
	return Response{}, ErrUnavailable
}

const (
	OpKeepAwake         Op = "keep-awake"          // login user: the host child applies the availability policy
	OpSSHAuthorizedKeys Op = "ssh-authorized-keys" // login user: PaperboatSshd's authorized keys (Windows)
)

func init() {
	Required[OpKeepAwake] = RoleUser
	Required[OpSSHAuthorizedKeys] = RoleUser
}

type KeepAwakeArgs struct {
	On     bool   `json:"on"`
	Reason string `json:"reason,omitempty"`
}

type SSHAuthorizedKeysArgs struct {
	Keys      []string `json:"keys"`
	Principal string   `json:"principal"`
	Revoked   []string `json:"revoked,omitempty"`
}

func (a SSHAuthorizedKeysArgs) Validate() error {
	if len(a.Keys) > 64 || len(a.Revoked) > 4096 || a.Principal == "" || len(a.Principal) > 256 {
		return errors.New("invalid authorized keys request")
	}
	return nil
}
