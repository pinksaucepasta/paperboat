package adminapi

import (
	"context"
	"errors"
	"net"
)

// Stubs for P4 (admin socket) so P2 compiles; L9 removes this file at integration.

// ListenUnix opens statedir.AdminSocket() (root-owned 0755 RunDir, socket 0666). TODO(l9-p4).
func ListenUnix() (net.Listener, error) { return nil, errors.New("adminapi.ListenUnix: TODO(l9-p4)") }

// Serve answers admin requests on l until ctx ends, checking each caller's role from kernel peer credentials
// before calling sup. TODO(l9-p4).
func Serve(ctx context.Context, l net.Listener, sup Supervisor) error {
	<-ctx.Done()
	return l.Close()
}

// More P4 stubs (L9 2026-12-09: KeepAwake, SSHAuthorizedKeys, UpdateSettings ops). TODO(l9-p4).

const (
	OpKeepAwake         Op = "keep-awake"          // login user: the host child applies the availability policy
	OpSSHAuthorizedKeys Op = "ssh-authorized-keys" // login user: PaperboatSshd's authorized keys (Windows)
	OpUpdateSettings    Op = "update-settings"     // login user: automatic updates on/off, maintenance time
)

func init() {
	Required[OpKeepAwake] = RoleUser
	Required[OpSSHAuthorizedKeys] = RoleUser
	Required[OpUpdateSettings] = RoleUser
}

type KeepAwakeArgs struct {
	On     bool   `json:"on"`
	Reason string `json:"reason,omitempty"`
}

type UpdateSettingsArgs struct {
	Enabled   *bool  `json:"enabled,omitempty"`
	LocalTime string `json:"local_time,omitempty"`
}

// SSHAuthorizedKeysArgs mirrors P6's stub.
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

// Call sends one request to paperboatd. TODO(l9-p4).
func Call(ctx context.Context, request Request) (Response, error) { return Response{}, ErrUnavailable }

// ListenPipe opens statedir.AdminPipe (Windows). TODO(l9-p4).
func ListenPipe() (net.Listener, error) { return nil, errors.New("adminapi.ListenPipe: TODO(l9-p4)") }

// ErrTrustPending mirrors P4 173f545546: the browser certificate trust waits for the person at the computer.
var ErrTrustPending = errors.New("browser certificate trust is waiting for approval at this computer")

// UpdateFromArgs mirrors P4: an administrator names a local release file by absolute path (L9: plus Force).
type UpdateFromArgs struct {
	Path  string `json:"path"`
	Force bool   `json:"force,omitempty"`
}
