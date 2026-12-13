//go:build darwin || linux || windows

package availability

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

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
	on := policy.Mode == hostservice.KeepAwake
	args, err := json.Marshal(adminapi.KeepAwakeArgs{On: on, Version: policy.Version, Reason: "availability policy " + strconv.FormatInt(policy.Version, 10)})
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
	var seen adminapi.Observation
	if err := json.Unmarshal(response.Result, &seen); err != nil {
		return Observation{}, localFailure(errors.Join(ErrInvalid, err))
	}
	// paperboatd's own answer, taken as it is once it is about this policy and is well formed.
	if seen.On != on || seen.Version != policy.Version || seen.ObservedAt.IsZero() || seen.HostServiceVersion == "" ||
		!validStatus(seen.Status, seen.ErrorCode) || !validUpdateHealth(seen.UpdateHealth) {
		return Observation{}, localFailure(ErrInvalid)
	}
	return Observation{Schema: PolicySchemaV1, Mode: policy.Mode, Version: seen.Version, Status: seen.Status, ObservedAt: seen.ObservedAt.UTC(),
		ErrorCode: seen.ErrorCode, HostServiceVersion: seen.HostServiceVersion, HostServiceScope: "system", UpdateRollbacks: seen.UpdateRollbacks,
		UpdateHealth: seen.UpdateHealth}, nil
}

func validStatus(status, code string) bool {
	return status == "applied" && code == "" || (status == "unsupported" || status == "error") && code != ""
}

// validUpdateHealth: update reporting is independent of applying the power policy, so "unknown" is a valid answer.
func validUpdateHealth(value string) bool {
	return value == "unknown" || value == "healthy" || value == "recovery_required"
}
