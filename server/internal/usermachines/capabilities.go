package usermachines

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

const MachineCapabilitiesSchemaV1 = "paperboat.machine-capabilities/v1"

// MachineCapabilitySelection is which services the machine's home policy (its owner's personal policy, or the owning
// team's) leaves on for everyone: a src ["*"] deny turns one off. The machine refuses what is off and closes what
// runs (cli hostruntime machineCapabilityController); who may use what is decided by the policy at admission.
type MachineCapabilitySelection struct {
	Terminal      bool `json:"terminal"`
	Exec          bool `json:"exec"`
	ManagedSSH    bool `json:"managed_ssh"`
	Files         bool `json:"files"`
	PreviewManage bool `json:"preview_manage"`
	PrivateAccess bool `json:"private_access"`
}

type MachineCapabilityPolicy struct {
	Schema  string                     `json:"schema"`
	Desired MachineCapabilitySelection `json:"desired"`
}

func (s *Service) MachineCapabilitiesEnabled() bool { return s != nil && s.db != nil }

func (s *Service) ResolveMachineCapabilities(ctx context.Context, machineID, environmentID string) (MachineCapabilityPolicy, error) {
	policy := MachineCapabilityPolicy{Schema: MachineCapabilitiesSchemaV1}
	d := &policy.Desired
	err := s.db.Pool().QueryRow(ctx, `SELECT NOT paperboat.machine_policy_denies('',m.id,'terminal'),NOT paperboat.machine_policy_denies('',m.id,'exec'),
 NOT paperboat.machine_policy_denies('',m.id,'managed_ssh'),NOT paperboat.machine_policy_denies('',m.id,'files'),
 NOT paperboat.machine_policy_denies('',m.id,'preview_manage'),NOT paperboat.machine_policy_denies('',m.id,'private_access')
 FROM paperboat.user_machines m WHERE m.id=$1 AND m.environment_id=$2 AND m.deleted_at IS NULL`, machineID, environmentID).
		Scan(&d.Terminal, &d.Exec, &d.ManagedSSH, &d.Files, &d.PreviewManage, &d.PrivateAccess)
	if errors.Is(err, pgx.ErrNoRows) {
		return MachineCapabilityPolicy{}, ErrNotFound
	}
	return policy, err
}
