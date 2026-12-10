//go:build darwin || linux || windows

package availability

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostservice"
)

// callAdmin is paperboatd's admin socket (pipe on Windows); tests replace it.
var callAdmin = adminapi.Call

// NewHostClient hands the resolved policy to paperboatd with adminapi.OpKeepAwake: the host child runs as the
// login user, and only paperboatd (root/SYSTEM) may keep the computer awake. The path argument is unused (the
// host-service sockets are gone).
func NewHostClient(_ string, timeout time.Duration) (*HostClient, error) {
	if timeout <= 0 {
		return nil, ErrInvalid
	}
	return &HostClient{timeout: timeout}, nil
}

func (c *HostClient) Apply(ctx context.Context, policy Resolution) (Observation, error) {
	if policy.Schema != PolicySchemaV1 || !validMode(policy.Mode) || policy.Version < 0 {
		return Observation{}, ErrInvalid
	}
	args, err := json.Marshal(adminapi.KeepAwakeArgs{On: policy.Mode == hostservice.KeepAwake, Reason: "availability policy " + strconv.FormatInt(policy.Version, 10)})
	if err != nil {
		return Observation{}, localFailure(err)
	}
	callCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	response, err := callAdmin(callCtx, adminapi.Request{Op: adminapi.OpKeepAwake, Args: args})
	if err != nil {
		return Observation{}, localFailure(err)
	}
	if !response.OK {
		return Observation{}, localFailure(errors.New(response.Error))
	}
	return Observation{Schema: PolicySchemaV1, Mode: policy.Mode, Version: policy.Version, Status: "applied", ObservedAt: time.Now().UTC(),
		HostServiceVersion: buildinfo.Version, HostServiceScope: "system", UpdateHealth: "unknown"}, nil
}
