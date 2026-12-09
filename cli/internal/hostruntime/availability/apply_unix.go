//go:build darwin || linux

package availability

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostservice"
)

func (c *HostClient) Apply(ctx context.Context, policy Resolution) (observation Observation, resultErr error) {
	if policy.Schema != PolicySchemaV1 || !validMode(policy.Mode) || policy.Version < 0 {
		return Observation{}, ErrInvalid
	}
	connection, err := dialAvailabilityHostService(ctx, c.socketPath, c.timeout)
	if err != nil {
		return Observation{}, localFailure(err)
	}
	defer func() {
		if closeErr := connection.Close(); closeErr != nil {
			observation = Observation{}
			resultErr = localFailure(errors.Join(resultErr, closeErr))
		}
	}()
	if err := connection.SetDeadline(time.Now().Add(c.timeout)); err != nil {
		return Observation{}, localFailure(err)
	}
	request := hostservice.Request{Schema: hostservice.ProtocolV1, Operation: "apply_availability", Mode: policy.Mode, Version: policy.Version}
	if err := json.NewEncoder(connection).Encode(request); err != nil {
		return Observation{}, localFailure(err)
	}
	if err := closeAvailabilityHostServiceWrite(connection); err != nil {
		return Observation{}, localFailure(err)
	}
	decoder := json.NewDecoder(io.LimitReader(connection, 16<<10))
	decoder.DisallowUnknownFields()
	var response hostservice.Response
	var extra any
	if err := decoder.Decode(&response); err != nil {
		return Observation{}, localFailure(errors.Join(ErrInvalid, err))
	}
	if err := decoder.Decode(&extra); err != io.EOF {
		if err != nil {
			return Observation{}, localFailure(errors.Join(ErrInvalid, err))
		}
		return Observation{}, localFailure(ErrInvalid)
	}
	if response.Schema != hostservice.ProtocolV1 || response.DesiredMode != policy.Mode || response.DesiredVersion != policy.Version || response.ObservedMode != policy.Mode || response.ObservedVersion != policy.Version || response.ObservedAt.IsZero() || response.HostServiceVersion == "" || response.Scope != "system" || !validStatus(response.Status, response.ErrorCode) || !validUpdateHealth(response.UpdateHealth) {
		return Observation{}, localFailure(ErrInvalid)
	}
	return Observation{Schema: PolicySchemaV1, Mode: response.ObservedMode, Version: response.ObservedVersion, Status: response.Status, ObservedAt: response.ObservedAt.UTC(), ErrorCode: response.ErrorCode, HostServiceVersion: response.HostServiceVersion, HostServiceScope: response.Scope, UpdateRollbacks: response.UpdateRollbacks, UpdateHealth: response.UpdateHealth}, nil
}
