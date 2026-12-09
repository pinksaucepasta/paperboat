package adminapi

import (
	"context"
	"errors"
)

// Stubs for P4 (admin socket owner). Removed at integration.

// Call sends one request to paperboatd (P4).
func Call(ctx context.Context, request Request) (Response, error) {
	return Response{}, ErrUnavailable
}

// OpSSHAuthorizedKeys (proposed by P6 for P4/P2): the host child (login user) asks paperboatd to reconcile
// PaperboatSshd's authorized keys, which sshd requires to be writable only by SYSTEM/Administrators. Today this goes
// over the Windows host-service pipe, which P6 deletes. P2's supervisor routes it to a Platform that implements
// SSHKeysReconciler.
const OpSSHAuthorizedKeys Op = "ssh-authorized-keys"

const (
	maxSSHAuthorizedKeys = 64
	maxSSHRevoked        = 4096
)

// SSHAuthorizedKeysArgs carries the user CA keys, the principal and the revoked key ids for PaperboatSshd.
type SSHAuthorizedKeysArgs struct {
	Keys      []string `json:"keys"`
	Principal string   `json:"principal"`
	Revoked   []string `json:"revoked,omitempty"`
}

// Validate bounds the request before paperboatd uses it.
func (a SSHAuthorizedKeysArgs) Validate() error {
	if len(a.Keys) > maxSSHAuthorizedKeys || len(a.Revoked) > maxSSHRevoked || a.Principal == "" || len(a.Principal) > 256 {
		return errors.New("invalid authorized keys request")
	}
	return nil
}

// SSHKeysReconciler is implemented by the Windows supervisor.Platform.
type SSHKeysReconciler interface {
	ReconcileSSHAuthorizedKeys(ctx context.Context, args SSHAuthorizedKeysArgs) (changed bool, err error)
}

func init() { Required[OpSSHAuthorizedKeys] = RoleUser }
