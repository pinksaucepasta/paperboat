//go:build windows

package runtime

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"encoding/json"
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

type windowsAuthorizedKeysClient interface {
	ReconcileAuthorizedKeys(context.Context, []string, string, []string) (bool, error)
}

// The host child asks paperboatd (admin pipe) to write PaperboatSshd's authorized keys: the file must be writable by
// SYSTEM/Administrators only, so the login user cannot write it itself (P6; the host-service pipe is deleted).
var newWindowsAuthorizedKeysClient = func(time.Duration) (windowsAuthorizedKeysClient, error) {
	return adminSSHKeysClient{}, nil
}

type adminSSHKeysClient struct{}

func (adminSSHKeysClient) ReconcileAuthorizedKeys(ctx context.Context, keys []string, principal string, revoked []string) (bool, error) {
	args, err := json.Marshal(adminapi.SSHAuthorizedKeysArgs{Keys: keys, Principal: principal, Revoked: revoked})
	if err != nil {
		return false, err
	}
	response, err := adminapi.Call(ctx, adminapi.Request{Op: adminapi.OpSSHAuthorizedKeys, Args: args})
	if err != nil {
		return false, err
	}
	if !response.OK {
		return false, errors.New(response.Error)
	}
	var result struct {
		Changed bool `json:"changed"`
	}
	if len(response.Result) > 0 {
		if err := json.Unmarshal(response.Result, &result); err != nil {
			return false, err
		}
	}
	return result.Changed, nil
}

func reconcilePlatformAuthorizedKeys(stateRoot string, _ uint32, keys []string, principal string, revoked []string) (bool, error) {
	expectedRoot := filepath.Join(statedir.Base(), "ssh")
	if !filepath.IsAbs(stateRoot) || filepath.Clean(stateRoot) != stateRoot || !strings.EqualFold(stateRoot, expectedRoot) {
		return false, ErrProductionInvalid
	}
	const timeout = 5 * time.Second
	client, err := newWindowsAuthorizedKeysClient(timeout)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return client.ReconcileAuthorizedKeys(ctx, keys, principal, revoked)
}
