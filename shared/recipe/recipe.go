// Package recipe is the recipe file (PLAN F26): its schema, validation with file:line:col errors
// and did-you-mean suggestions, the canonical JSON the server stores, and the recipe token. The
// CLI, the server and the console (through the server) use this one package.
package recipe

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/jsonfile"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/policy"
	"github.com/tailscale/hujson"
)

// Limits of one recipe; the server and the client check the same values. The count caps are the
// built-in values of shared/clientcaps (Default); validation reads clientcaps.Current(), which a
// client sets from the server (server/internal/limits).
const (
	MaxSourceBytes = 64 << 10
	MaxExpires     = 365 * 24 * time.Hour
	MinOffline     = 5 * time.Minute
	MaxOffline     = 30 * 24 * time.Hour
	MinLifetime    = 5 * time.Minute
	MaxLifetime    = 365 * 24 * time.Hour
)

// Recipe is the canonical form: defaults filled, durations as written ("30m", "7d"). The tags are the
// recipe file's schema (see schema.go).
type Recipe struct {
	Schema             string              `json:"$schema,omitempty" doc:"The address of this file's JSON Schema, so editors check and complete it; Paperboat ignores it." examples:"[\"https://example.test/recipe.schema.json\"]"`
	Tags               []string            `json:"tags,omitempty" pattern:"^[a-z0-9][a-z0-9._-]{0,62}$" maxItems:"32" doc:"Tags every machine paired from this recipe gets, which a reach entry or policy rule can name as tag:<name>." examples:"[[\"ci\"], [\"homelab\", \"vm\"]]"`
	Reach              []policy.ScopeEntry `json:"reach,omitempty" maxItems:"64" doc:"What a machine paired from this recipe may reach with its own pb besides itself; a tag no machine carries yet is accepted and matches once one does." examples:"[[{\"dst\": [\"tag:ci\"], \"allow\": [\"exec\", \"files\"]}]]"`
	Expires            string              `json:"expires" ref:"durationExpires" default:"\"90d\"" doc:"How long the recipe's token pairs new machines, counted from creation or from the last change of this value; rotate the recipe to extend it." examples:"[\"30d\", \"365d\"]"`
	MaxMachines        int                 `json:"max_machines,omitempty" minimum:"1" maximum:"2147483647" doc:"The most machines that may be paired from this recipe at once, with no limit beyond the plan when left out; a removed machine leaves the count." examples:"[1, 20]"`
	RemoveAfterOffline string              `json:"remove_after_offline,omitempty" ref:"durationOffline" doc:"How long a paired machine may stay offline before it is removed; never when left out." examples:"[\"30m\", \"7d\"]"`
	MachineLifetime    string              `json:"machine_lifetime,omitempty" ref:"durationLifetime" doc:"How long after pairing a machine is removed, online or not; never when left out." examples:"[\"8h\", \"7d\"]"`
	Env                *Env                `json:"env,omitempty" doc:"The ENV vaults machines paired from this recipe read." examples:"[{\"vaults\": [\"canary-env\"]}]"`
	Config             *Config             `json:"config,omitempty" doc:"The config sync repository these machines pull; a machine with this section only pulls, never pushes." examples:"[{\"repository\": \"dotfiles\"}]"`
	Tunnels            []Tunnel            `json:"tunnels,omitempty" maxItems:"16" doc:"Tunnels opened on each machine when it pairs." examples:"[[{\"target\": \"8123\", \"access\": \"private\"}]]"`
	Services           []Service           `json:"services,omitempty" maxItems:"16" doc:"Services each machine publishes when it pairs: one of its ports, a LAN host or a LAN range reached through it." examples:"[[{\"target\": \"192.168.1.10\", \"name\": \"nas\", \"ports\": [22, 443]}]]"`
	ExitNode           bool                `json:"exit_node,omitempty" doc:"Whether each machine is offered as an exit node when it pairs; policy decides who may use it." examples:"[true]"`
}

type Env struct {
	Vaults []string `json:"vaults" required:"true" pattern:"^[a-z0-9][a-z0-9-]{0,62}$" maxItems:"16" doc:"The names of the ENV vaults of this workspace that the recipe reads; their keys are wrapped to the recipe's token on your computer." examples:"[[\"canary-env\"], [\"ci\", \"staging\"]]"`
	Shell  bool     `json:"shell" default:"true" doc:"Whether the vault values are also set in terminals and commands on the machine." examples:"[false]"`
}

type Config struct {
	Repository string `json:"repository" required:"true" minLength:"1" maxLength:"253" doc:"The name of a config sync repository of this workspace." examples:"[\"dotfiles\"]"`
	OnConflict string `json:"on_conflict,omitempty" ref:"onConflict" doc:"What happens when a file differs on the machine and in the repository, also at the first sync: ask, or repository_wins, which keeps the machine's version as a copy; later changes still wait for approval unless the repository's config sync file sets automatic_updates." examples:"[\"repository_wins\"]"`
}

type Tunnel struct {
	Name       string   `json:"name,omitempty" pattern:"^[a-z0-9][a-z0-9-]{0,62}$" doc:"The tunnel's name: lowercase letters, digits and -, up to 63 characters." examples:"[\"dashboard\"]"`
	Target     string   `json:"target" required:"true" minLength:"1" maxLength:"253" doc:"What the tunnel opens: one of the machine's ports, a host and port, or an address with http, https, h2c, tcp, udp or unix in front." examples:"[\"8123\", \"192.168.1.10:8080\", \"https://localhost:8443\"]"`
	Access     string   `json:"access,omitempty" ref:"accessMode" doc:"Who can open the tunnel; the policy's default_access when left out." examples:"[\"private\"]"`
	Allow      []string `json:"allow,omitempty" minItems:"1" maxItems:"100" minLength:"3" maxLength:"254" doc:"The people who can also open this private web tunnel after signing in: email addresses, or *@example.com for everyone at a domain." examples:"[[\"ana@example.com\", \"*@example.com\"]]"`
	Subdomain  string   `json:"subdomain,omitempty" pattern:"^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$" doc:"For a web tunnel: the name its address starts with, instead of a random one. One tunnel at a time has a name, so of several machines from this recipe only the first gets it." examples:"[\"my-shop\"]"`
	TTL        string   `json:"ttl,omitempty" ref:"durationTunnel" doc:"How long the tunnel stays open; until the machine is removed when left out." examples:"[\"2h\", \"7d\"]"`
	Domain     string   `json:"domain,omitempty" minLength:"1" maxLength:"253" doc:"A custom domain of this workspace to serve the tunnel on." examples:"[\"tunnel.example.test\"]"`
	HostHeader string   `json:"host_header,omitempty" minLength:"1" maxLength:"253" doc:"The host name sent to the local server in the Host header, for servers that check it, without a port." examples:"[\"localhost\"]"`
}

func (t Tunnel) scheme() string {
	port, origin := t.Origin()
	if port != 0 {
		return "http"
	}
	scheme, _, _ := strings.Cut(origin, "://")
	return scheme
}

// Key names this entry of a recipe's tunnels. A machine keeps the tunnel it made from an entry while the entry's key stays;
// who may open it (Allow) is no part of it, because that changes on the tunnel itself.
func (t Tunnel) Key() string {
	t.Allow = nil
	entry, _ := json.Marshal(t)
	return fmt.Sprintf("%x", sha256.Sum256(entry))
}

// Origin is the tunnel's target as pb tunnel create takes it: a port alone, or scheme://address.
func (t Tunnel) Origin() (port int, origin string) {
	if port, err := strconv.Atoi(t.Target); err == nil {
		return port, ""
	}
	if !strings.Contains(t.Target, "://") {
		return 0, "http://" + t.Target
	}
	return 0, t.Target
}

// Service is published from the pairing machine: target is a port, an IP address, a DNS name or a CIDR, as in
// pb service publish.
type Service struct {
	Target string                   `json:"target" required:"true" minLength:"1" maxLength:"253" doc:"What the service points at: one of the machine's ports, a LAN IP address or DNS name, or a LAN range in CIDR form." examples:"[\"192.168.1.10\", \"10.0.0.0/24\", \"3000\"]"`
	Name   string                   `json:"name,omitempty" pattern:"^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$" doc:"The service's name, <name>.<machine>.<domain>: lowercase letters, digits and -, not a number; derived from the target when left out, required for a port." examples:"[\"nas\"]"`
	Ports  machineservices.PortList `json:"ports,omitempty" minItems:"1" ref:"servicePort" doc:"The ports of a LAN host or range, each a port or a range, a UDP one with /udp; left out, a host gets the common ports its machine finds open and you add the rest." examples:"[[22, 443], [\"8000-8100\", \"53/udp\"]]"`
}

// Canonical is the JSON the client sends and the server stores.
func (r Recipe) Canonical() []byte {
	b, _ := json.Marshal(r)
	return b
}

// ExpiresIn returns the parsed duration (0 = not set); OfflineAfter and Lifetime do the same for their fields.
func (r Recipe) ExpiresIn() time.Duration    { d, _ := ParseDuration(r.Expires); return d }
func (r Recipe) OfflineAfter() time.Duration { d, _ := ParseDuration(r.RemoveAfterOffline); return d }
func (r Recipe) Lifetime() time.Duration     { d, _ := ParseDuration(r.MachineLifetime); return d }

// Vaults returns the vault names the recipe reads.
func (r Recipe) Vaults() []string {
	if r.Env == nil {
		return nil
	}
	return r.Env.Vaults
}

var nameExpression = lazyre.New(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ValidName reports whether s is a recipe or vault name: lowercase letters, digits and '-', up to 63.
func ValidName(s string) bool { return nameExpression.MatchString(s) }

// Extension ends every recipe file name.
const Extension = ".jsonc"

// NameFromFile is the recipe name of a file: its base name without the extension ("ci.jsonc" → "ci").
func NameFromFile(path string) (string, error) {
	base := filepath.Base(path)
	name := strings.TrimSuffix(base, Extension)
	if !strings.HasSuffix(base, Extension) {
		return "", fmt.Errorf("%s: a recipe file ends in %s, like ci.jsonc", base, Extension)
	}
	if !ValidName(name) {
		return "", fmt.Errorf("%s: the recipe name comes from the file name, and %q is not one: use lowercase letters, digits and -, up to 63 characters, like ci.jsonc", base, name)
	}
	return name, nil
}

var durationExpression = lazyre.New(`^([1-9][0-9]{0,5})([mhd])$`)

// ParseDuration reads "30m", "12h" or "7d".
func ParseDuration(s string) (time.Duration, bool) {
	m := durationExpression.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	n, _ := strconv.Atoi(m[1])
	unit := map[string]time.Duration{"m": time.Minute, "h": time.Hour, "d": 24 * time.Hour}[m[2]]
	return time.Duration(n) * unit, true
}

// Error is one problem in a recipe file. Line and Col are 0 when the position is unknown (JSON).
type Error struct {
	File      string
	Line, Col int
	Path      string
	Message   string
}

func (e *Error) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("%s:%d:%d: %s", e.File, e.Line, e.Col, e.Message)
	}
	if e.Path != "" {
		return fmt.Sprintf("%s: %s: %s", e.File, e.Path, e.Message)
	}
	return e.File + ": " + e.Message
}

// Errors are every problem found, in file order.
type Errors []*Error

func (e Errors) Error() string {
	lines := make([]string, len(e))
	for i, x := range e {
		lines[i] = x.Error()
	}
	return strings.Join(lines, "\n")
}

// Parse reads a recipe file (HuJSON: JSON with comments and trailing commas) and returns its canonical
// form. file only names the file in errors. Every problem is reported, with line and column.
func Parse(file string, src []byte) (Recipe, error) {
	file = filepath.Base(file)
	if len(src) > MaxSourceBytes {
		return Recipe{}, Errors{{File: file, Message: fmt.Sprintf("the file is %d bytes; a recipe is at most %d", len(src), MaxSourceBytes)}}
	}
	src = bytes.Clone(src) // hujson.Parse aliases its input and Standardize blanks comments in place
	v, err := hujson.Parse(src)
	if err != nil {
		return Recipe{}, syntaxError(file, err)
	}
	loc := jsonfile.Locate(src, v)
	v.Standardize()
	dec := json.NewDecoder(bytes.NewReader(v.Pack()))
	dec.UseNumber()
	var raw map[string]any
	if err := dec.Decode(&raw); err != nil || raw == nil {
		return Recipe{}, Errors{{File: file, Line: 1, Col: 1, Message: "a recipe is a JSON object: { ... }"}}
	}
	return validate(file, raw, loc)
}

var syntaxPosition = lazyre.New(`^hujson: line (\d+), column (\d+): `)

func syntaxError(file string, err error) error {
	e := &Error{File: file, Message: strings.TrimPrefix(err.Error(), "hujson: ")}
	if m := syntaxPosition.FindStringSubmatch(err.Error()); m != nil {
		e.Line, _ = strconv.Atoi(m[1])
		e.Col, _ = strconv.Atoi(m[2])
		e.Message = strings.TrimPrefix(err.Error(), m[0])
	}
	return Errors{e}
}
