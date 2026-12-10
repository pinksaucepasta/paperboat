//go:build darwin || linux || windows

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/rootupdate"
)

// adminUpdateState reads this computer's update state from paperboatd (rootupdate, the one owner of updates) over
// the admin socket (the admin pipe on Windows), which every local account may ask for it (adminapi.OpUpdateState,
// RoleOther).
type adminUpdateState struct{}

func (adminUpdateState) UpdateState(ctx context.Context) (rootupdate.Status, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	response, err := adminapi.Call(ctx, adminapi.Request{Op: adminapi.OpUpdateState})
	if errors.Is(err, adminapi.ErrNotRoot) {
		return rootupdate.Status{Reason: "user mode"}, nil // a paperboatd that is not root (LocalSystem on Windows) installs no updates
	}
	if err != nil {
		return rootupdate.Status{}, err
	}
	var status rootupdate.Status
	if err := json.Unmarshal(response.Result, &status); err != nil {
		return rootupdate.Status{}, err
	}
	return status, nil
}
