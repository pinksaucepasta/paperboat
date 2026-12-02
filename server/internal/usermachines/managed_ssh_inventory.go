package usermachines

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// MachineSSH is a listed machine's managed SSH target, present only when the caller may use
// managed SSH on it and the target belongs to its current installation. It carries what every
// daemon otherwise fetched per machine from /ssh-target and /ssh-host-keys on each inventory
// refresh (N machines x N lookups across an account). HostKeyGeneration is 0 until the machine
// has an active host key set for its current installation.
type MachineSSH struct {
	OSUser            string `json:"os_user"`
	Port              int32  `json:"port"`
	TargetGeneration  int64  `json:"target_generation"`
	HostKeyGeneration int64  `json:"host_key_generation"`
	// HostKeys are the active host key set's public keys, the strings GET /ssh-host-keys?state=active returns in
	// `keys`, so a daemon serves known_hosts without a control call per ssh. A promotion publishes the inventory topic.
	HostKeys []string `json:"host_keys,omitempty"`
	// HostKeyConflict is present while another live machine of the account has the same host keys (a cloned image).
	// It is a warning: both machines get managed SSH.
	HostKeyConflict *HostKeyConflict `json:"host_key_conflict,omitempty"`
	// Unreachable: the machine reports that its SSH server does not answer (observed capability ssh_unreachable).
	Unreachable bool `json:"unreachable,omitempty"`
}

// HostKeyConflict names the other machine only when the caller may see it.
type HostKeyConflict struct {
	MachineName string `json:"machine_name,omitempty"`
}

// describeManagedSSH fills MachineSSH with one lock-free query. The authority predicate is the
// one GET /ssh-target and /ssh-host-keys apply (ResolveMachineSSHUseAuthorityForUpdate); the
// caller's own live personal machines are answered first, as the access functions' first branch
// does, so they cost no function calls; management is next (cheap), then machine_capability_allowed's team
// branch without the nested functions (see inventoryFilter).
func (s *Service) describeManagedSSH(ctx context.Context, account string, machines ...*UserMachine) error {
	if len(machines) == 0 {
		return nil
	}
	ids := make([]string, 0, len(machines))
	byID := make(map[string]*UserMachine, len(machines))
	for _, machine := range machines {
		ids = append(ids, machine.ID)
		byID[machine.ID] = machine
	}
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT m.id,t.os_user,t.target_port,t.machine_generation,coalesce(h.machine_generation,0),coalesce('ssh_unreachable'=ANY(m.observed_capabilities),false),c.user_machine_id IS NOT NULL,
 coalesce((SELECT json_agg(k.public_key ORDER BY member.ordinal) FROM machine_ssh_host_keys member JOIN machine_ssh_host_key_owners k ON k.fingerprint=member.fingerprint AND k.user_machine_id=member.user_machine_id WHERE member.set_id=h.id),'[]'::json),
 CASE WHEN o.user_id=$1 OR machine_management_allowed($1,o.id) THEN coalesce(nullif(o.alias,''),o.id) END
 FROM user_machines m
 JOIN machine_ssh_targets t ON t.user_machine_id=m.id AND t.machine_generation=m.installation_generation
 LEFT JOIN machine_ssh_host_key_sets h ON h.user_machine_id=m.id AND h.state='active' AND h.machine_generation=m.installation_generation
 LEFT JOIN machine_ssh_host_key_conflicts c ON c.user_machine_id=m.id
 LEFT JOIN user_machines o ON o.id=c.other_machine_id
 WHERE m.id=ANY($2::text[]) AND m.state NOT IN ('revoked','disconnected','deleted')
 AND ((m.owner_team_id IS NULL AND m.user_id=$1 AND m.revoked_at IS NULL AND m.deleted_at IS NULL)
  OR machine_management_allowed($1,m.id)
  OR EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.resource_kind='machine' AND b.resource_id=m.id
   AND NOT isempty(workspace_policy_rule_ports($1,b.team_id,m.id,'managed_ssh')) AND team_machine_bound_for($1,b.team_id,m.id)))`, account, ids)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var ssh MachineSSH
		var conflict bool
		var otherName sql.NullString
		var keys []byte
		if err := rows.Scan(&id, &ssh.OSUser, &ssh.Port, &ssh.TargetGeneration, &ssh.HostKeyGeneration, &ssh.Unreachable, &conflict, &keys, &otherName); err != nil {
			return errors.Join(err, rows.Close())
		}
		if err := json.Unmarshal(keys, &ssh.HostKeys); err != nil {
			return errors.Join(err, rows.Close())
		}
		if conflict {
			ssh.HostKeyConflict = &HostKeyConflict{MachineName: otherName.String}
		}
		if machine := byID[id]; machine != nil {
			machine.SSH = &ssh
		}
	}
	return errors.Join(rows.Err(), rows.Close())
}
