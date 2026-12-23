package installation

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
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
	Audit *audit.Writer
	Now   func() time.Time
	// The names tunnels get, which a node must know before it starts.
	PreviewDomain, TunnelDomain, RuntimeDomain string
}

const (
	CodePrefix = "pbm_"
	codeLife   = time.Hour
	codesOpen  = 20

	defaultRegion = "main"
)

var (
	ErrParts           = errors.New("name the parts the machine runs, each once; the file storage only runs beside the server")
	ErrRunsElsewhere   = errors.New("another machine runs this part")
	ErrRunsServer      = errors.New("this machine runs the server")
	ErrMachineNotFound = errors.New("machine not found")
	ErrMachine         = errors.New("the machine's description is invalid")

	errCodeUnknown = &selfhost.JoinError{Code: "join_unknown", Message: "This install line is not valid. " + joinAgain}
	errCodeUsed    = &selfhost.JoinError{Code: "join_used", Message: "This install line was already used for another machine. " + joinAgain}
	errCodeExpired = &selfhost.JoinError{Code: "join_expired", Message: "This install line has expired: it is good for one hour. " + joinAgain}

	versionPattern = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)
	addressPattern = regexp.MustCompile(`^[A-Za-z0-9.:-]{1,253}$`)
	regionPattern  = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
)

const joinAgain = "In the admin panel open Main servers, choose Add a machine and run the new line."

// many reports a part that several machines may run at once; every other part has one place.
func many(part string) bool {
	return part == string(installation.Node) || part == string(installation.Watcher)
}

func validParts(parts []string) bool {
	seen := map[string]bool{}
	for _, part := range parts {
		if seen[part] || !slices.Contains(installation.Parts, installation.Part(part)) {
			return false
		}
		seen[part] = true
	}
	return len(parts) > 0 && (!seen[string(installation.Storage)] || seen[string(installation.Server)])
}

// CreateCode makes the code of the line that adds a machine with parts. It cannot be read again. Without an operator it is for the
// server's own machine (paperboat-server admin machine-code): the machine that joins with it takes its parts over from one that is
// gone, as after a restore.
func (m *Machines) CreateCode(ctx context.Context, operator string, parts []string) (text string, expires time.Time, err error) {
	if !validParts(parts) {
		return "", expires, ErrParts
	}
	secret := make([]byte, 32)
	_, _ = rand.Read(secret) // never fails
	text, expires = CodePrefix+base64.RawURLEncoding.EncodeToString(secret), m.Now().UTC().Add(codeLife).Truncate(time.Second)
	err = m.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := lockMachines(ctx, tx); err != nil {
			return err
		}
		if operator != "" {
			if err := onlyHere(ctx, tx, parts); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM paperboat.installation_join_codes WHERE expires_at<$1::timestamptz-interval '1 day'`, m.Now().UTC()); err != nil {
			return err
		}
		var open int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM paperboat.installation_join_codes WHERE used_at IS NULL AND expires_at>$1`, m.Now().UTC()).Scan(&open); err != nil {
			return err
		}
		if open >= codesOpen {
			return selfhost.ErrLimit
		}
		if _, err := tx.Exec(ctx, `INSERT INTO paperboat.installation_join_codes(code_hash,parts,created_by,expires_at) VALUES($1,$2,$3,$4)`,
			hash(text), parts, operator, expires); err != nil {
			return err
		}
		return m.record(ctx, tx, operator, "main_server.line_created", "main-servers", strings.Join(parts, ", "))
	})
	if err != nil {
		return "", expires, err
	}
	return text, expires, nil
}

func hash(code string) []byte { sum := sha256.Sum256([]byte(code)); return sum[:] }

// lockMachines makes changes to who runs what one after another.
func lockMachines(ctx context.Context, tx *db.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('installation_machines',0))`)
	return err
}

func single(parts []string) []string { return slices.DeleteFunc(slices.Clone(parts), many) }

// onlyHere refuses parts that have one place and already run somewhere.
func onlyHere(ctx context.Context, tx *db.Tx, parts []string) error {
	var taken bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.installation_machines WHERE parts && $1::text[])`, single(parts)).Scan(&taken); err != nil {
		return err
	}
	if taken {
		return ErrRunsElsewhere
	}
	return nil
}

// takeOver takes parts that have one place from the machines that had them; a machine that has nothing left is gone.
func takeOver(ctx context.Context, tx *db.Tx, machine string, parts []string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM paperboat.installation_machines WHERE machine_id<>$1 AND parts <@ $2::text[]`, machine, single(parts)); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE paperboat.installation_machines SET parts=ARRAY(SELECT p FROM unnest(parts) p WHERE p<>ALL($2::text[]) ORDER BY 1)
 WHERE machine_id<>$1 AND parts && $2::text[]`, machine, single(parts))
	return err
}

func (m *Machines) record(ctx context.Context, tx *db.Tx, operator, event, id, name string) error {
	actor := audit.ActorAdmin
	if operator == "" { // pbh on the server's own machine
		actor = audit.ActorSystem
	}
	return m.Audit.WriteTx(ctx, tx, audit.Event{ActorUserID: operator, ActorType: actor, EventType: event, ResourceType: "main_server", ResourceID: id, TargetName: name})
}

// JoinRequest is what a new machine says about itself. Without a PublicKey it only asks what the code is for.
type JoinRequest struct {
	Code      string `json:"code"`
	PublicKey string `json:"public_key,omitempty"`
	Name      string `json:"name,omitempty"`
	Address   string `json:"address,omitempty"`
	Version   string `json:"version,omitempty"`
	Region    string `json:"region,omitempty"` // of its node; empty: the first region
}

// Joined is what the machine runs and, for a node, how it is set up.
type Joined struct {
	MachineID string   `json:"machine_id,omitempty"`
	Parts     []string `json:"parts"`
	Node      *Node    `json:"node,omitempty"`
}

type Node struct {
	Region        string `json:"region"`
	EndpointHost  string `json:"endpoint_host"` // empty: the server makes no DNS names, the machine uses its address
	PreviewDomain string `json:"preview_domain"`
	TunnelDomain  string `json:"tunnel_domain"`
	RuntimeDomain string `json:"runtime_domain"`
}

func (in JoinRequest) valid() (ed25519.PublicKey, bool) {
	key, err := base64url.Decode(in.PublicKey)
	named := in.Name != "" && in.Name == strings.TrimSpace(in.Name) && utf8.ValidString(in.Name) && utf8.RuneCountInString(in.Name) <= 80 &&
		!strings.ContainsFunc(in.Name, func(r rune) bool { return !unicode.IsPrint(r) })
	return key, err == nil && len(key) == ed25519.PublicKeySize && named && addressPattern.MatchString(in.Address) &&
		versionPattern.MatchString(in.Version) && (in.Region == "" || regionPattern.MatchString(in.Region))
}

// Join adds the machine that sent r with body. It may send the same request again as long as the code is good.
func (m *Machines) Join(ctx context.Context, r *http.Request, body []byte, in JoinRequest) (Joined, error) {
	if in.PublicKey == "" {
		code, err := m.code(ctx, m.Store.Pool(), in.Code)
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
	err := m.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := lockMachines(ctx, tx); err != nil {
			return err
		}
		code, err := m.code(ctx, tx, in.Code)
		again := code.user == id
		switch {
		case err != nil:
			return err
		case code.user != "" && !again:
			return errCodeUsed
		case again: // its parts are its own already
		case code.operator == "":
			err = takeOver(ctx, tx, id, code.parts)
		default:
			err = onlyHere(ctx, tx, code.parts)
		}
		if err != nil {
			return err
		}
		// A machine that is in already gets the new parts beside those it has.
		if err := tx.QueryRow(ctx, `INSERT INTO paperboat.installation_machines(machine_id,name,parts,public_key,address,version) VALUES($1,$2,$3,$4,$5,$6)
 ON CONFLICT (machine_id) DO UPDATE SET name=excluded.name,address=excluded.address,version=excluded.version,
  parts=ARRAY(SELECT DISTINCT unnest(installation_machines.parts||excluded.parts) ORDER BY 1) RETURNING parts`,
			id, in.Name, code.parts, []byte(key), in.Address, in.Version).Scan(&out.Parts); err != nil {
			return err
		}
		if out.Node, err = m.node(ctx, tx, id, out.Parts, in.Region); err != nil || again {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE paperboat.installation_join_codes SET machine_id=$2,used_at=$3 WHERE code_hash=$1`, hash(in.Code), id, m.Now().UTC()); err != nil {
			return err
		}
		return m.record(ctx, tx, "", "main_server.joined", id, in.Name)
	})
	if err != nil {
		return Joined{}, err
	}
	return out, nil
}

type rowReader interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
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
	err = from.QueryRow(ctx, `SELECT parts,created_by,coalesce(machine_id,''),expires_at FROM paperboat.installation_join_codes WHERE code_hash=$1`, hash(text)).Scan(&c.parts, &c.operator, &c.user, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, errCodeUnknown
	}
	if err == nil && !expires.After(m.Now()) {
		return c, errCodeExpired
	}
	return c, err
}

// node is how the machine's node is set up. Its DNS name carries a piece of the machine's id, so it is the same on every try and
// never the name of another machine.
func (m *Machines) node(ctx context.Context, tx *db.Tx, id string, parts []string, region string) (*Node, error) {
	if !slices.Contains(parts, string(installation.Node)) {
		return nil, nil
	}
	if region == "" {
		err := tx.QueryRow(ctx, `SELECT id FROM paperboat.operator_regions WHERE enabled ORDER BY created_at,id LIMIT 1`).Scan(&region)
		if errors.Is(err, pgx.ErrNoRows) {
			region = defaultRegion
		} else if err != nil {
			return nil, err
		}
	}
	node := &Node{Region: region, PreviewDomain: m.PreviewDomain, TunnelDomain: m.TunnelDomain, RuntimeDomain: m.RuntimeDomain}
	if m.Nodes.Names != nil {
		node.EndpointHost = m.Nodes.Names.NodeName(region, id[len(id)-8:])
	}
	return node, nil
}

// machine is the machine that signed r with body.
func (m *Machines) machine(ctx context.Context, r *http.Request, body []byte) (id string, parts []string, err error) {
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

// ClaimRequest is a joined machine whose node waits to be claimed: where and with which code.
type ClaimRequest struct {
	Address string `json:"address"`
	Code    string `json:"code"`
}

// ClaimNode claims the node of the machine that sent r for everyone on this server.
func (m *Machines) ClaimNode(ctx context.Context, r *http.Request, body []byte) error {
	id, parts, err := m.machine(ctx, r, body)
	if err != nil {
		return err
	}
	var in ClaimRequest
	if json.Unmarshal(body, &in) != nil || !slices.Contains(parts, string(installation.Node)) {
		return ErrMachine
	}
	key, err := m.Nodes.ClaimGlobal(ctx, in.Address, in.Code)
	if err != nil {
		return err
	}
	_, err = m.Store.Pool().Exec(ctx, `UPDATE paperboat.installation_machines SET node_public_key=$2 WHERE machine_id=$1`, id, key)
	return err
}

// Remove takes a machine out of the installation: its node is removed and its signature is good for nothing from now on.
func (m *Machines) Remove(ctx context.Context, operator, id string) error {
	var parts, nodes []string
	err := m.Store.Pool().QueryRow(ctx, `SELECT parts,ARRAY(SELECT i.id FROM paperboat.selfhost_installations i
 WHERE i.installation_public_key=m.node_public_key AND i.scope_kind='global' AND i.state='active' ORDER BY i.id) FROM paperboat.installation_machines m WHERE machine_id=$1`, id).Scan(&parts, &nodes)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrMachineNotFound
	}
	if err != nil {
		return err
	}
	if slices.Contains(parts, string(installation.Server)) {
		return ErrRunsServer
	}
	for _, node := range nodes {
		if err := m.Nodes.RemoveScoped(ctx, operator, node, true); err != nil {
			return fmt.Errorf("remove the machine's node: %w", err)
		}
	}
	return m.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := lockMachines(ctx, tx); err != nil {
			return err
		}
		var name string
		err := tx.QueryRow(ctx, `DELETE FROM paperboat.installation_machines WHERE machine_id=$1 AND NOT 'server'=ANY(parts) RETURNING name`, id).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrMachineNotFound
		}
		if err != nil {
			return err
		}
		return m.record(ctx, tx, operator, "main_server.removed", id, name)
	})
}
