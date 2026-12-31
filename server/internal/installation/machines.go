package installation

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// Machines are the machines of the installation. One is added with the line an admin made: the code in it is good once, for an
// hour, and only its hash is kept. The machine brings a key it made itself and signs every later request with it
// (shared/installation Sign).
//
// Prior art: teleport's join tokens with roles (lib/web/join_tokens.go), k3s's one join line.
type Machines struct {
	Store *db.DB
	Nodes *selfhost.Service
	Now   func() time.Time
	// The names tunnels get, which a node must know before it starts.
	TunnelDomain, RuntimeDomain string
	// ClientAddressKey is what the pages beside the server sign their visitors' addresses with (config ConsoleClientIPKey). A page on
	// another machine has a key made from it for that machine (installation.PageKey).
	ClientAddressKey string
	// UseStorage has the server keep its files in the storage that a machine of the installation runs from now on, for operator. given
	// runs in the transaction that changes it; its error leaves everything as it was.
	UseStorage func(ctx context.Context, operator string, keys installation.StorageKeys, given func(context.Context, *db.Tx) error) error
	// OwnTracker: the server reports to an error tracker of its owner, so no machine can run one for it.
	OwnTracker bool
}

const (
	CodePrefix = "pbm_"
	codeLife   = time.Hour
	codesOpen  = 20
)

var (
	ErrParts           = errors.New("name the parts the machine runs, each once; a command of the admin panel adds the console, the admin panel or the watcher")
	ErrRunsElsewhere   = errors.New("another machine runs this part")
	ErrOwnTracker      = errors.New("the server reports to an error tracker of its owner")
	ErrRunsServer      = selfhost.ErrMachineRunsServer
	ErrMachineNotFound = selfhost.ErrMachineNotFound
	ErrMachine         = errors.New("the machine's description is invalid")

	errCodeUnknown = &selfhost.JoinError{Code: "join_unknown", Message: "This install command is not valid. " + joinAgain}
	errCodeUsed    = &selfhost.JoinError{Code: "join_used", Message: "This install command was already used for another machine. " + joinAgain}
	errCodeGone    = &selfhost.JoinError{Code: "join_used", Message: "This install command was already used, and what it added no longer runs on this machine. " + joinAgain}
	errCodeExpired = &selfhost.JoinError{Code: "join_expired", Message: "This install command has expired: it is good for one hour. " + joinAgain}

	versionPattern = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)
)

const joinAgain = "In the admin panel open Servers, choose Add server and run the new command."

// many reports a part that several machines may run at once; every other part has one place.
func many(part string) bool {
	return part == string(installation.Node) || part == string(installation.Watcher)
}

// notOffered reports a part that no command under Servers adds: a node is added under Regions, the database before the server is set up.
func notOffered(part string) bool {
	return part != string(installation.Watcher) && !canLeave(part)
}

func validParts(parts []string) bool {
	seen := map[string]bool{}
	for _, part := range parts {
		if seen[part] || !slices.Contains(installation.Parts, installation.Part(part)) {
			return false
		}
		seen[part] = true
	}
	return len(parts) > 0
}

// CommandLine made a code with `pbh admin machine` on the server’s machine, before anybody can sign in to the admin panel. The code is
// checked and works like one from the admin panel.
const CommandLine = "pbh admin machine"

// InstallCommand is what is run on the new machine. The code is in the environment: a command line can be read by everyone there.
func InstallCommand(releaseURL, code, apiURL string) string {
	return "curl -fsSL " + strings.TrimRight(releaseURL, "/") + "/selfhost | PAPERBOAT_JOIN=" + code + " sh -s -- --api " + apiURL
}

// CreateCode makes the code of the line that adds a machine with parts. It cannot be read again. Without an operator it is for the
// server's own machine (paperboat-server admin machine-code): the machine that joins with it takes its parts over from one that is
// gone, as after a restore.
func (m *Machines) CreateCode(ctx context.Context, operator string, parts []string) (text string, expires time.Time, err error) {
	if !validParts(parts) || operator != "" && slices.ContainsFunc(parts, notOffered) {
		return "", expires, ErrParts
	}
	if operator != "" && m.OwnTracker && slices.Contains(parts, string(installation.Tracker)) {
		return "", expires, ErrOwnTracker
	}
	secret := make([]byte, 32)
	_, _ = rand.Read(secret) // never fails
	text, expires = CodePrefix+base64.RawURLEncoding.EncodeToString(secret), m.Now().UTC().Add(codeLife).Truncate(time.Second)
	err = m.inTx(ctx, func(tx *sql.Tx) error {
		if err := lockMachines(ctx, tx); err != nil {
			return err
		}
		if operator != "" {
			if err := onlyHere(ctx, tx, parts); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM paperboat.installation_join_codes WHERE expires_at<$1::timestamptz-interval '1 day'`, m.Now().UTC()); err != nil {
			return err
		}
		var open int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM paperboat.installation_join_codes WHERE used_at IS NULL AND expires_at>$1`, m.Now().UTC()).Scan(&open); err != nil {
			return err
		}
		if open >= codesOpen {
			return selfhost.ErrLimit
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO paperboat.installation_join_codes(code_hash,parts,created_by,expires_at) VALUES($1,$2,$3,$4)`,
			hash(text), parts, operator, expires); err != nil {
			return err
		}
		return record(ctx, tx, operator, "main_server.line_created", "main-servers", strings.Join(parts, ", "))
	})
	if err != nil {
		return "", expires, err
	}
	return text, expires, nil
}

func hash(code string) []byte { sum := sha256.Sum256([]byte(code)); return sum[:] }

func (m *Machines) inTx(ctx context.Context, fn func(*sql.Tx) error) (err error) {
	tx, err := m.Store.SQL().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if failed := tx.Rollback(); failed != nil && !errors.Is(failed, sql.ErrTxDone) {
			err = errors.Join(err, failed)
		}
	}()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// lockMachines makes changes to who runs what one after another.
func lockMachines(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('installation_machines',0))`)
	return err
}

func single(parts []string) []string { return slices.DeleteFunc(slices.Clone(parts), many) }

// onlyHere refuses parts that have one place and already run somewhere. A page may leave the server's machine: it runs on both until
// the new one serves it (Pages).
func onlyHere(ctx context.Context, tx *sql.Tx, parts []string) error {
	var taken bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.installation_machines WHERE parts && $1::text[] OR parts && $2::text[] AND 'server'<>ALL(parts))`,
		withoutPages(single(parts)), pagesOf(parts)).Scan(&taken); err != nil {
		return err
	}
	if taken {
		return ErrRunsElsewhere
	}
	return nil
}

// removeReplacedServer takes away the machine that ran the server when machine joins in its place, as after a restore. Its node would
// stay listed, and hold the address when that is the same one.
func (m *Machines) removeReplacedServer(ctx context.Context, tx *sql.Tx, machine string, parts []string) error {
	server := string(installation.Server)
	if !slices.Contains(parts, server) {
		return nil
	}
	var gone string
	err := tx.QueryRowContext(ctx, `SELECT machine_id FROM paperboat.installation_machines WHERE machine_id<>$1 AND $2=ANY(parts)`, machine, server).Scan(&gone)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return m.Nodes.RemoveReplacedServer(ctx, tx, gone)
}

// takeOver takes parts that have one place from the machines that had them; a machine that has nothing left is gone.
func takeOver(ctx context.Context, tx *sql.Tx, machine string, parts []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM paperboat.installation_machines WHERE machine_id<>$1 AND parts <@ $2::text[]`, machine, single(parts)); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE paperboat.installation_machines SET parts=ARRAY(SELECT p FROM unnest(parts) p WHERE p<>ALL($2::text[]) ORDER BY 1)
 WHERE machine_id<>$1 AND parts && $2::text[]`, machine, single(parts))
	return err
}

func record(ctx context.Context, tx *sql.Tx, operator, event, id, name string) error {
	actor := audit.ActorAdmin
	if operator == "" || operator == CommandLine { // pbh on the server's own machine
		operator, actor = "", audit.ActorSystem
	}
	return audit.WriteSQLTx(ctx, tx, audit.Event{ActorUserID: operator, ActorType: actor, EventType: event, ResourceType: "main_server", ResourceID: id, TargetName: name})
}

// JoinRequest is what a new machine says about itself. Without a PublicKey it only asks what the code is for.
type JoinRequest struct {
	Code       string `json:"code"`
	PublicKey  string `json:"public_key,omitempty"`
	Name       string `json:"name,omitempty"`
	Address    string `json:"address,omitempty"`
	Version    string `json:"version,omitempty"`
	RegionName string `json:"region_name,omitempty"`
	RegionID   string `json:"region_id,omitempty"`
	NodeID     string `json:"node_id,omitempty"`
}

// Joined is what the machine runs and, for a node, how it is set up.
type Joined struct {
	MachineID string   `json:"machine_id,omitempty"`
	Parts     []string `json:"parts"`
	Node      *Node    `json:"node,omitempty"`
	// ClientAddressKey is for a machine that got a console or admin panel, which signs its visitors' addresses with it.
	ClientAddressKey string `json:"client_address_key,omitempty"`
}

type Node struct {
	Region        string `json:"region"`
	EndpointHost  string `json:"endpoint_host"` // empty: the server makes no DNS names, the machine uses its address
	TunnelDomain  string `json:"tunnel_domain"`
	RuntimeDomain string `json:"runtime_domain"`
}

func (in JoinRequest) valid() (ed25519.PublicKey, bool) {
	key, err := base64url.Decode(in.PublicKey)
	named := in.Name != "" && in.Name == strings.TrimSpace(in.Name) && utf8.ValidString(in.Name) && utf8.RuneCountInString(in.Name) <= 80 &&
		!strings.ContainsFunc(in.Name, func(r rune) bool { return !unicode.IsPrint(r) })
	regionNameOK := in.RegionName == ""
	if !regionNameOK {
		_, err := installation.ValidRegionName(in.RegionName)
		regionNameOK = err == nil
	}
	regionIDOK := in.RegionID == "" || installation.ValidNodeID(in.RegionID) && len(in.RegionID) <= installation.NodeIDMax-2
	return key, err == nil && len(key) == ed25519.PublicKeySize && named && installation.ValidAddress(in.Address) &&
		versionPattern.MatchString(in.Version) && regionNameOK && regionIDOK && (in.NodeID == "" || installation.ValidNodeID(in.NodeID))
}

// Join adds the machine that sent r with body. It may send the same request again as long as the code is good.
func (m *Machines) Join(ctx context.Context, r *http.Request, body []byte, in JoinRequest) (Joined, error) {
	if in.PublicKey == "" {
		code, err := m.code(ctx, m.Store.SQL(), in.Code)
		return Joined{Parts: code.parts}, err
	}
	key, ok := in.valid()
	if !ok {
		return Joined{}, ErrMachine
	}
	id := installation.IDOf(key)
	if sent, err := installation.MachineID(r); err != nil || sent != id {
		return Joined{}, installation.ErrSignature
	}
	if err := installation.Verify(r, body, key, m.Now()); err != nil { // it holds the key it brings
		return Joined{}, err
	}
	out := Joined{MachineID: id}
	err := m.inTx(ctx, func(tx *sql.Tx) error {
		if err := lockMachines(ctx, tx); err != nil {
			return err
		}
		code, err := m.code(ctx, tx, in.Code)
		again := code.user == id
		if err == nil && again { // the same line again gives back only what the machine still has: a page may have moved away since
			if code.parts, err = stillRuns(ctx, tx, id, code.parts); err == nil && len(code.parts) == 0 {
				err = errCodeGone
			}
		}
		whole := code.operator == "" && slices.Contains(code.parts, string(installation.Server)) // set up as one, or restored
		standby := pagesOf(code.parts)
		withPages := len(standby) > 0
		if whole {
			standby = []string{}
		} else if code.operator != "" && slices.Contains(code.parts, string(installation.Tracker)) { // until it answers there (Pages)
			standby = append(standby, string(installation.Tracker))
		}
		switch {
		case err != nil:
			return err
		case code.user != "" && !again:
			return errCodeUsed
		case again: // its parts are its own already
		case code.operator == "":
			if err = m.removeReplacedServer(ctx, tx, id, code.parts); err == nil && whole {
				err = takeOver(ctx, tx, id, code.parts)
			} else if err == nil {
				err = takeOver(ctx, tx, id, withoutPages(code.parts))
			}
		default:
			err = onlyHere(ctx, tx, code.parts)
		}
		if err != nil {
			return err
		}
		if err := sameAddress(ctx, tx, id, in.Address); err != nil {
			return err
		}
		// A machine that is in already gets the new parts beside those it has.
		var now []byte
		if err := tx.QueryRowContext(ctx, `INSERT INTO paperboat.installation_machines(machine_id,name,parts,public_key,address,version,standby) VALUES($1,$2,$3,$4,$5,$6,$7)
 ON CONFLICT (machine_id) DO UPDATE SET name=excluded.name,address=excluded.address,version=excluded.version,
  parts=ARRAY(SELECT DISTINCT unnest(installation_machines.parts||excluded.parts) ORDER BY 1),
  standby=installation_machines.standby||ARRAY(SELECT p FROM unnest(excluded.standby) p WHERE p<>ALL(installation_machines.parts)) RETURNING to_json(parts)`,
			id, in.Name, code.parts, []byte(key), in.Address, in.Version, standby).Scan(&now); err != nil {
			return err
		}
		if err := json.Unmarshal(now, &out.Parts); err != nil {
			return err
		}
		if code.operator != "" && withPages && !slices.Contains(out.Parts, string(installation.Server)) { // the server's machine has the key itself
			out.ClientAddressKey = installation.PageKey(m.ClientAddressKey, id)
		}
		if out.Node, err = m.node(ctx, tx, id, out.Parts, strings.TrimSpace(in.RegionName), in.RegionID, in.NodeID); err != nil || again {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE paperboat.installation_join_codes SET machine_id=$2,used_at=$3 WHERE code_hash=$1`, hash(in.Code), id, m.Now().UTC()); err != nil {
			return err
		}
		return record(ctx, tx, "", "main_server.joined", id, in.Name)
	})
	if err != nil {
		return Joined{}, err
	}
	return out, nil
}

// stillRuns are those of parts that machine id has.
func stillRuns(ctx context.Context, tx *sql.Tx, id string, parts []string) (still []string, err error) {
	var data []byte
	if err = tx.QueryRowContext(ctx, `SELECT to_json(ARRAY(SELECT p FROM unnest(parts) p WHERE p=ANY($2::text[]) ORDER BY 1)) FROM paperboat.installation_machines WHERE machine_id=$1`, id, parts).Scan(&data); err == nil {
		err = json.Unmarshal(data, &still)
	}
	return still, err
}

// sameAddress refuses another address for machine id once its node is claimed: the node is reached at the one it was claimed at.
func sameAddress(ctx context.Context, tx *sql.Tx, id, address string) error {
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM paperboat.installation_machines WHERE machine_id=$1 FOR UPDATE`, id); err != nil { // a claim that ends meanwhile
		return err
	}
	var claimed string
	err := tx.QueryRowContext(ctx, `SELECT m.address FROM paperboat.installation_machines m WHERE m.machine_id=$1 AND m.address<>$2 AND EXISTS(SELECT 1 FROM paperboat.selfhost_installations i
 WHERE i.installation_public_key=m.node_public_key AND i.scope_kind='global' AND i.state='active' AND i.claim_complete)`, id, address).Scan(&claimed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &selfhost.JoinError{Code: "join_refused", Message: "The node of this machine was added at " + claimed + " and stays there. Set " + installation.Address + " back to it, or remove the node in the admin panel and set it up again."}
}

type rowReader interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// code is a code that is still good: what it is for, who made it and the machine that used it already.
type code struct {
	parts          []string
	operator, user string
}

func (m *Machines) code(ctx context.Context, from rowReader, text string) (c code, err error) {
	if !strings.HasPrefix(text, CodePrefix) || len(text) > 128 {
		return c, errCodeUnknown
	}
	var expires time.Time
	var parts []byte
	err = from.QueryRowContext(ctx, `SELECT to_json(parts),created_by,coalesce(machine_id,''),expires_at FROM paperboat.installation_join_codes WHERE code_hash=$1`, hash(text)).Scan(&parts, &c.operator, &c.user, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return c, errCodeUnknown
	}
	if err == nil {
		err = json.Unmarshal(parts, &c.parts)
	}
	if err == nil && !expires.After(m.Now()) {
		return c, errCodeExpired
	}
	return c, err
}

// node is how the machine's node is set up. An existing claimed node keeps its region and address; a new node requires
// regionName, regionID and nodeID (never inventing a region or ID).
func (m *Machines) node(ctx context.Context, tx *sql.Tx, id string, parts []string, regionName, regionID, nodeID string) (*Node, error) {
	if !slices.Contains(parts, string(installation.Node)) {
		return nil, nil
	}
	var region string
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(node_region,'') FROM paperboat.installation_machines WHERE machine_id=$1 AND node_public_key IS NOT NULL`, id).Scan(&region); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if region == "" {
		switch {
		case regionName == "":
			return nil, &selfhost.JoinError{Code: "join_refused", Message: "Set " + installation.RegionName + " in " + installation.SettingsFile + " and run pbh apply again."}
		case regionID == "":
			return nil, &selfhost.JoinError{Code: "join_refused", Message: "Set " + installation.RegionID + " in " + installation.SettingsFile + " and run pbh apply again."}
		case nodeID == "":
			return nil, &selfhost.JoinError{Code: "join_refused", Message: "Set " + installation.NodeID + " in " + installation.SettingsFile + " and run pbh apply again."}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO paperboat.operator_regions(id,display_name,enabled) VALUES($1,$2,true) ON CONFLICT (id) DO NOTHING`, regionID, regionName); err != nil {
			return nil, err
		}
		region = regionID
		if _, err := tx.ExecContext(ctx, `UPDATE paperboat.installation_machines SET node_region=$2,node_region_name=$3 WHERE machine_id=$1`, id, region, regionName); err != nil {
			return nil, err
		}
	}
	host, err := m.Nodes.NextMachineHost(ctx, tx, region, id, nodeID)
	if err != nil {
		return nil, err
	}
	node := &Node{Region: region, TunnelDomain: m.TunnelDomain, RuntimeDomain: m.RuntimeDomain, EndpointHost: host}
	return node, nil
}

// Signer is the machine that signed r with body.
func (m *Machines) Signer(ctx context.Context, r *http.Request, body []byte) (id string, parts []string, err error) {
	if id, err = installation.MachineID(r); err != nil {
		return "", nil, err
	}
	var key []byte
	if !utf8.ValidString(id) {
		return "", nil, installation.ErrSignature
	}
	err = m.Store.Pool().QueryRow(ctx, `SELECT public_key,parts FROM paperboat.installation_machines WHERE machine_id=$1`, id).Scan(&key, &parts)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", nil, err
	}
	return id, parts, installation.Verify(r, body, key, m.Now())
}

// ClaimNode claims the node of the machine that sent r with its claim code, for everyone on this server.
func (m *Machines) ClaimNode(ctx context.Context, r *http.Request, body []byte) error {
	id, _, err := m.Signer(ctx, r, body)
	if err != nil {
		return err
	}
	var in struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(body, &in) != nil || in.Code == "" {
		return ErrMachine
	}
	if err = m.Nodes.ClaimMachine(ctx, id, in.Code); errors.Is(err, selfhost.ErrMachineNotFound) {
		return ErrMachine // it runs no node, or was removed meanwhile
	}
	return err
}

// Remove takes a machine out of the installation: its node is removed and its signature is good for nothing from now on.
func (m *Machines) Remove(ctx context.Context, operator, id string) error {
	return m.Nodes.RemoveMachine(ctx, operator, id)
}
