package selfhost

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// A machine an admin added (installation.Machines) runs at most one node, for everyone on this server. The server decided where it
// stands, its region and its name; the machine only proves with the claim that the node is there. The machine's row names the
// node's key from the transaction that creates the node on, so removing the machine always finds it.

var (
	ErrMachineNotFound   = errors.New("machine not found")
	ErrMachineRunsServer = errors.New("this machine runs the server")

	errMachineSetup = &JoinError{"join_refused", "The node of this machine is not set up as the server said. Run pbh apply again."}
	errMachineNode  = &JoinError{"join_refused", "This machine has a node already. Remove it in the admin panel under Servers, then add it again."}
	errAddressTaken = &JoinError{"join_refused", "Another node has this address already. Remove it in the admin panel, or use another address."}
	errMachineName  = &JoinError{"join_refused", "Another node has the name of this one. Remove it in the admin panel under Regions first."}
)

// machineNode is what the server gave the machine: a claim that says anything else is refused.
type machineNode struct{ id, name, address, region, host, slug string }

type sqlQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// NextMachineHost chooses the DNS name of the node of machine id in region inside tx: an existing node keeps the name it
// already has; a new node uses wantSlug (stored on installation_machines.node_slug) when given, else <prefix>-<name slug>
// (with a -2, ... suffix on collision). It returns "" when this server makes no DNS names. It takes the global scope lock
// so concurrent joins and panel lines never collide.
func (s *Service) NextMachineHost(ctx context.Context, tx *sql.Tx, region, id, wantSlug string) (string, error) {
	if err := lockScope(ctx, tx, globalScope); err != nil {
		return "", err
	}
	var key []byte
	if err := tx.QueryRowContext(ctx, `SELECT node_public_key FROM paperboat.installation_machines WHERE machine_id=$1`, id).Scan(&key); err != nil {
		return "", err
	}
	if len(key) == 0 && wantSlug != "" {
		if err := s.setMachineSlug(ctx, tx, region, id, wantSlug); err != nil {
			return "", err
		}
	}
	if s.Names == nil {
		return "", nil
	}
	return s.machineHost(ctx, tx, region, id, key)
}

func (s *Service) machineRegionPrefix(ctx context.Context, q sqlQuerier, region string) (string, error) {
	var regionName string
	if err := q.QueryRowContext(ctx, `SELECT display_name FROM paperboat.operator_regions WHERE id=$1`, region).Scan(&regionName); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	return NodePrefix(region, regionName), nil
}

func (s *Service) takenGlobalSlugs(ctx context.Context, q sqlQuerier, exceptMachine string) (map[string]bool, error) {
	taken := map[string]bool{}
	rows, err := q.QueryContext(ctx, `SELECT slug FROM paperboat.selfhost_servers WHERE scope_kind='global' AND scope_id='global'
 UNION SELECT slug FROM paperboat.selfhost_join_tokens WHERE scope_kind='global' AND scope_id='global' AND used_at IS NULL AND expires_at>now()
 UNION SELECT split_part(n.endpoint_host,'.',1) FROM paperboat.selfhost_installations i
  JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
  WHERE i.scope_kind='global' AND i.state='active' AND n.endpoint_host<>''
 UNION SELECT node_slug FROM paperboat.installation_machines
  WHERE 'node'=ANY(parts) AND node_public_key IS NULL AND node_slug IS NOT NULL AND machine_id<>$1`, exceptMachine)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var slug string
		if err = rows.Scan(&slug); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		taken[slug] = true
	}
	return taken, errors.Join(rows.Err(), rows.Close())
}

func (s *Service) setMachineSlug(ctx context.Context, tx *sql.Tx, region, id, want string) error {
	prefix := NodePrefix(region, "")
	if err := installation.ValidateFullNodeID(prefix, want); err != nil {
		return &JoinError{"join_refused", "Invalid " + installation.NodeID + ": " + err.Error() + "."}
	}
	if s.Names != nil && !s.Names.ownName(s.Names.NodeName(want)) {
		return &JoinError{"join_refused", "A node cannot have the address " + s.Names.NodeName(want) + ". Choose another " + installation.NodeID + "."}
	}
	taken, err := s.takenGlobalSlugs(ctx, tx, id)
	if err != nil {
		return err
	}
	if taken[want] {
		return &JoinError{"join_refused", "Another node already uses " + want + ". Set a different " + installation.NodeID + " in " + installation.SettingsFile + " and run pbh apply again."}
	}
	_, err = tx.ExecContext(ctx, `UPDATE paperboat.installation_machines SET node_slug=$2 WHERE machine_id=$1`, id, want)
	return err
}

func (s *Service) machineHost(ctx context.Context, q sqlQuerier, region, id string, key []byte) (string, error) {
	if s.Names == nil {
		return "", nil
	}
	if len(key) > 0 {
		var host string
		err := q.QueryRowContext(ctx, `SELECT n.endpoint_host FROM paperboat.selfhost_installations i
 JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
 WHERE i.installation_public_key=$1 AND i.scope_kind='global' AND i.state='active' AND n.endpoint_host<>'' LIMIT 1`, key).Scan(&host)
		if err == nil {
			return host, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
	}
	assigned, err := s.assignUnclaimedSlugs(ctx, q, region)
	if err != nil {
		return "", err
	}
	slug, ok := assigned[id]
	if !ok {
		return "", ErrMachineNotFound
	}
	return s.Names.NodeName(slug), nil
}

// assignUnclaimedSlugs gives each unclaimed node machine in region its chosen node_slug when set, else <prefix>-<name>
// (or <prefix>-<name>-2, ...) ordered by (joined_at, machine_id) so retries and concurrent joins agree.
func (s *Service) assignUnclaimedSlugs(ctx context.Context, q sqlQuerier, region string) (map[string]string, error) {
	if region == "" {
		return map[string]string{}, nil
	}
	prefix, err := s.machineRegionPrefix(ctx, q, region)
	if err != nil {
		return nil, err
	}
	maxName := max(1, regionSlugMax-len(prefix)-5) // room for "-" and a collision suffix
	taken, err := s.takenGlobalSlugs(ctx, q, "")
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT machine_id,name,coalesce(node_slug,'') FROM paperboat.installation_machines
 WHERE 'node'=ANY(parts) AND node_region=$1 AND node_public_key IS NULL ORDER BY joined_at,machine_id`, region)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	type pending struct{ id, name string }
	var automatic []pending
	for rows.Next() {
		var machineID, name, chosen string
		if err = rows.Scan(&machineID, &name, &chosen); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		if chosen != "" {
			out[machineID] = chosen
			taken[chosen] = true
			continue
		}
		automatic = append(automatic, pending{machineID, name})
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	for _, item := range automatic {
		base := installation.SlugBase(item.name, maxName)
		if base == "" || base == "r-" {
			base = "node"
		}
		candidate := prefix + "-" + base
		slug := candidate
		for n := 2; taken[slug] || !s.Names.ownName(s.Names.NodeName(slug)); n++ {
			slug = candidate + "-" + strconv.Itoa(n)
		}
		taken[slug] = true
		out[item.id] = slug
	}
	return out, nil
}

// machineSlugTaken reports whether an unclaimed machine already holds want as its assigned node ID.
func (s *Service) machineSlugTaken(ctx context.Context, q sqlQuerier, want string) (bool, error) {
	if s.Names == nil {
		return false, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT node_region FROM paperboat.installation_machines
 WHERE 'node'=ANY(parts) AND node_public_key IS NULL AND node_region IS NOT NULL ORDER BY 1`)
	if err != nil {
		return false, err
	}
	var regions []string
	for rows.Next() {
		var region string
		if err = rows.Scan(&region); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		regions = append(regions, region)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return false, err
	}
	for _, region := range regions {
		assigned, err := s.assignUnclaimedSlugs(ctx, q, region)
		if err != nil {
			return false, err
		}
		for _, slug := range assigned {
			if slug == want {
				return true, nil
			}
		}
	}
	return false, nil
}

func (s *Service) readMachine(ctx context.Context, from sqlQuerier, id, lock string) (m machineNode, key []byte, err error) {
	err = from.QueryRowContext(ctx, `SELECT name,address,coalesce(node_region,''),coalesce(node_slug,''),node_public_key FROM paperboat.installation_machines
 WHERE machine_id=$1 AND 'node'=ANY(parts)`+lock, id).Scan(&m.name, &m.address, &m.region, &m.slug, &key)
	if errors.Is(err, sql.ErrNoRows) {
		return m, nil, ErrMachineNotFound
	}
	if err != nil {
		return m, nil, err
	}
	m.id = id
	if m.host, err = s.machineHost(ctx, from, m.region, id, key); err != nil {
		return m, nil, err
	}
	if m.host == "" {
		m.host = m.address
	}
	return m, key, nil
}

// ClaimMachine claims the node of machine id, whose pbh made code. The caller proved that the machine asks.
func (s *Service) ClaimMachine(ctx context.Context, id, code string) error {
	machine, key, err := s.readMachine(ctx, s.database.SQL(), id, "")
	if err != nil {
		return err
	}
	if key != nil { // before anything is dialed; bindMachine checks the node's key itself
		if pin, _, err := parseCode(code); err == nil {
			var other bool
			if err = s.database.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
 WHERE i.installation_public_key=$1 AND i.scope_kind='global' AND i.state='active' AND i.claim_complete AND n.tls_spki_sha256 IS DISTINCT FROM $2)`, key, pin).Scan(&other); err != nil {
				return err
			}
			if other {
				return errMachineNode
			}
		}
	}
	address := net.JoinHostPort(machine.address, strconv.Itoa(edgeports.Claim))
	_, err = s.Enroll(ctx, "", EnrollRequest{Address: address, Code: code, Scope: Scope{Kind: "global"}, machine: &machine}, true)
	if errors.Is(err, ErrMachineNotFound) {
		return err
	}
	return joinFailure(err, address)
}

// matches reports whether the node is what the server gave the machine: both roles, in its region, under its name.
func (m *machineNode) matches(i Inspection) bool {
	return len(i.Components) == 2 && i.Components[0].Region == m.region && i.Components[1].Region == m.region && i.EndpointHost == m.host
}

// bindMachine ties the node with key to its machine, in the transaction that creates the node and under the scope lock, as
// RemoveMachine.
func (s *Service) bindMachine(ctx context.Context, tx *sql.Tx, m *machineNode, key []byte) error {
	now, bound, err := s.readMachine(ctx, tx, m.id, " FOR UPDATE")
	if err != nil {
		return err
	}
	if now != *m { // it joined again meanwhile
		return errMachineSetup
	}
	if bound != nil && !bytes.Equal(bound, key) {
		old, claimed, err := machineInstallations(ctx, tx, bound)
		if err != nil {
			return err
		}
		if claimed {
			return errMachineNode
		}
		if err = removeMachineServer(ctx, tx, bound); err != nil {
			return err
		}
		for _, id := range old { // a try that never worked; pbh starts over with a new node
			if err = removeTx(ctx, tx, id, "", Scope{Kind: "global", ID: "global"}); err != nil {
				return err
			}
		}
	}
	return oneRow(tx.ExecContext(ctx, `UPDATE paperboat.installation_machines SET node_public_key=$2 WHERE machine_id=$1`, m.id, key))
}

// addMachineServer stores the server the panel shows for the node of a machine, or finds it on a retry. When the server
// assigns DNS names its ID matches the node's host label so panel install lines skip it; otherwise it uses the chosen slug or name.
func (s *Service) addMachineServer(ctx context.Context, tx *sql.Tx, m *machineNode, key []byte, scope Scope) (string, error) {
	if s.Names != nil {
		if slug, ok := strings.CutSuffix(m.host, "."+s.Names.Domain); ok && slug != "" {
			return addServer(ctx, tx, key, scope, slug, m.name, m.region, m.address)
		}
	}
	if m.slug != "" {
		return addServer(ctx, tx, key, scope, m.slug, m.name, m.region, m.address)
	}
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(json_object_agg(slug,true),'{}') FROM paperboat.selfhost_servers WHERE scope_kind=$1 AND scope_id=$2`, scope.Kind, scope.ID).Scan(&raw); err != nil {
		return "", err
	}
	taken := map[string]bool{}
	if err := json.Unmarshal(raw, &taken); err != nil {
		return "", err
	}
	base := regionSlugBase(m.name)
	return addServer(ctx, tx, key, scope, uniqueRegionSlug(strings.TrimRight(base[:min(len(base), regionSlugMax-4)], "-"), taken), m.name, m.region, m.address)
}

func removeMachineServer(ctx context.Context, tx *sql.Tx, key []byte) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM paperboat.selfhost_servers WHERE scope_kind='global' AND server_id IN (SELECT server_id FROM paperboat.selfhost_installations WHERE installation_public_key=$1)`, key)
	return err
}

// stillBound checks, when the claim is complete, that the machine is what the claim began with.
func (s *Service) stillBound(ctx context.Context, tx *sql.Tx, m *machineNode, key []byte) error {
	now, bound, err := s.readMachine(ctx, tx, m.id, " FOR UPDATE")
	if err == nil && (now != *m || !bytes.Equal(bound, key)) {
		err = errMachineSetup
	}
	return err
}

// addressFree refuses a second global node at host where this server makes no DNS names: host is then where the node is reached.
// A claim that is not complete holds nothing. It runs under the scope lock.
func addressFree(ctx context.Context, tx *sql.Tx, host string, key []byte) error {
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(json_agg(n.endpoint_host),'[]') FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
 WHERE i.scope_kind='global' AND i.state='active' AND i.claim_complete AND i.installation_public_key<>$1`, key).Scan(&raw); err != nil {
		return err
	}
	var hosts []string
	if err := json.Unmarshal(raw, &hosts); err != nil {
		return err
	}
	if slices.ContainsFunc(hosts, func(other string) bool { return sameHost(other, host) }) {
		return errAddressTaken
	}
	return nil
}

func sameHost(a, b string) bool {
	x, errX := netip.ParseAddr(a)
	y, errY := netip.ParseAddr(b)
	return strings.EqualFold(a, b) || errX == nil && errY == nil && x.Unmap() == y.Unmap()
}

func oneRow(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.Join(err, ErrMachineNotFound)
	}
	return nil
}

// machineInstallations are the active parts of the node with key, and whether it was ever claimed completely.
func machineInstallations(ctx context.Context, tx *sql.Tx, key []byte) (ids []string, claimed bool, err error) {
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT coalesce(json_agg(id ORDER BY id),'[]'),coalesce(bool_or(claim_complete),false) FROM paperboat.selfhost_installations
 WHERE installation_public_key=$1 AND scope_kind='global' AND state='active'`, key).Scan(&raw, &claimed)
	if err == nil {
		err = json.Unmarshal(raw, &ids)
	}
	return ids, claimed, err
}

// RemoveMachine removes machine id and its node in one step. A claim of the node that is under way finds neither afterwards.
func (s *Service) RemoveMachine(ctx context.Context, operator, id string) (returnErr error) {
	if _, err := s.authorizeScope(ctx, operator, globalScope, true, true); err != nil {
		return err
	}
	tx, err := s.database.SQL().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { returnErr = withTransactionRollbackFailure("remove_machine", returnErr, tx.Rollback()) }()
	if err = removeMachine(ctx, tx, operator, id); err != nil {
		return err
	}
	return portTaken(tx.Commit())
}

// RemoveReplacedServer removes, in the transaction in which another machine takes its place, the machine that ran the server and is
// gone, with its node. The caller knows that the other one is the server's machine now.
func (s *Service) RemoveReplacedServer(ctx context.Context, tx *sql.Tx, id string) error {
	return removeMachine(ctx, tx, "", id)
}

// globalScope is the scope of everybody's nodes as Enroll locks it.
var globalScope = Scope{Kind: "global", ID: "global"}

// removeMachine is for an operator who may, or without one for the server's own machine.
func removeMachine(ctx context.Context, tx *sql.Tx, operator, id string) error {
	if err := lockScope(ctx, tx, globalScope); err != nil {
		return err
	}
	var name string
	var key []byte
	var server bool
	err := tx.QueryRowContext(ctx, `SELECT name,node_public_key,'server'=ANY(parts) FROM paperboat.installation_machines WHERE machine_id=$1 FOR UPDATE`, id).Scan(&name, &key, &server)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrMachineNotFound
	case err != nil:
		return err
	case server && operator != "":
		return ErrMachineRunsServer
	}
	if len(key) == ed25519.PublicKeySize {
		installations, _, err := machineInstallations(ctx, tx, key)
		if err != nil {
			return err
		}
		if err = removeMachineServer(ctx, tx, key); err != nil {
			return err
		}
		for _, installation := range installations {
			if err = removeTx(ctx, tx, installation, operator, globalScope); err != nil {
				return err
			}
		}
	}
	if err = oneRow(tx.ExecContext(ctx, `DELETE FROM paperboat.installation_machines WHERE machine_id=$1`, id)); err != nil {
		return err
	}
	actor := audit.ActorAdmin
	if operator == "" {
		actor = audit.ActorSystem
	}
	return audit.WriteSQLTx(ctx, tx, audit.Event{ActorUserID: operator, ActorType: actor, EventType: "main_server.removed", ResourceType: "main_server", ResourceID: id, TargetName: name})
}
