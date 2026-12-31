package recipe

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	pathpkg "path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/clientcaps"
	"github.com/pinksaucepasta/paperboat/shared/configsync"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/jsonfile"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/policy"
	"github.com/pinksaucepasta/paperboat/shared/tlscertwire"
	"github.com/pinksaucepasta/paperboat/shared/tunnelrouterules"
	"github.com/pinksaucepasta/paperboat/shared/viewerallow"
)

var (
	topKeys     = []string{"$schema", "tags", "reach", "expires", "max_machines", "remove_after_offline", "machine_lifetime", "env", "config", "tunnels", "services", "exit_node"}
	reachKeys   = []string{"dst", "allow", "ports"}
	envKeys     = []string{"vaults", "shell"}
	configKeys  = []string{"repository", "on_conflict"}
	tunnelKeys  = []string{"name", "target", "access", "allow", "subdomain", "ttl", "domain", "host_header"}
	serviceKeys = []string{"target", "name", "ports"}
)

// accessModes are who can open a tunnel, in the words of the policy's default_access.
var accessModes = []string{policy.AccessPublic, policy.AccessTeam, policy.AccessPrivate}

// tunnelInstead is what to write for a key somebody would guess from pb tunnel create's flags.
var tunnelInstead = map[string]string{
	"port": `"target": "3000"`, "from": `"target": "http://localhost:3000"`,
	"private": `"access": "private"`, "team": `"access": "team"`, "public": `"access": "public"`,
}

// subdomainPattern is the shape the server asks of an address name (tunnelv1.validateSubdomain).
var subdomainPattern = lazyre.New(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)

// MaxServices bounds a recipe's services block.
const MaxServices = 16

type checker struct {
	file string
	loc  *jsonfile.Locator
	errs Errors
}

// at records an error at path; onValue points at the value instead of the key.
func (c *checker) at(path []string, onValue bool, format string, args ...any) {
	e := &Error{File: c.file, Path: "/" + strings.Join(path, "/"), Message: fmt.Sprintf(format, args...)}
	line, keyCol, valueCol := c.loc.Key(path)
	e.Line, e.Col = line, keyCol
	if onValue && valueCol > 0 {
		e.Col = valueCol
	}
	c.errs = append(c.errs, e)
}

func validate(file string, raw map[string]any, loc *jsonfile.Locator) (Recipe, error) {
	c := &checker{file: file, loc: loc}
	r := Recipe{Expires: "90d"}
	for _, d := range loc.Duplicates {
		line, col := loc.LineCol(d.Offset)
		c.errs = append(c.errs, &Error{File: file, Line: line, Col: col, Path: "/" + strings.Join(d.Path, "/"), Message: fmt.Sprintf("%q appears more than once.", d.Path[len(d.Path)-1])})
	}
	c.unknown(nil, raw, topKeys)
	if v, ok := raw["$schema"]; ok {
		if _, isString := v.(string); !isString {
			c.at([]string{"$schema"}, true, `"$schema" must be a string, like "$schema": "https://example.test/recipe.schema.json".`)
		}
	}
	r.Tags = c.names(raw, nil, "tags", clientcaps.Current().RecipeTags, func(s string) bool { return policy.ValidName(s) }, "a tag name is lowercase letters, digits, '.', '_' or '-', like \"tags\": [\"ci\"]")
	if v, ok := c.duration(raw, nil, "expires", `"90d"`, time.Minute, MaxExpires); ok {
		r.Expires = v
	}
	if d, ok := ParseDuration(r.Expires); ok && d > MaxExpires {
		c.at([]string{"expires"}, false, "expires must be at most 365d. Rotate the recipe to extend it.")
	}
	if v, ok := raw["max_machines"]; ok {
		n, isInt := integer(v)
		if !isInt || n < 1 || n > math.MaxInt32 {
			c.at([]string{"max_machines"}, true, "max_machines must be a whole number, like \"max_machines\": 20.")
		}
		r.MaxMachines = int(n)
	}
	r.RemoveAfterOffline, _ = c.duration(raw, nil, "remove_after_offline", `"30m", "12h" or "7d" (5m to 30d)`, MinOffline, MaxOffline)
	r.MachineLifetime, _ = c.duration(raw, nil, "machine_lifetime", `"8h" or "7d" (5m to 365d)`, MinLifetime, MaxLifetime)
	for i, t := range c.objects(raw, "reach", clientcaps.Current().RecipeReach) {
		r.Reach = append(r.Reach, c.reach([]string{"reach", strconv.Itoa(i)}, t))
	}
	if t, ok := c.table(raw, "env"); ok {
		c.unknown([]string{"env"}, t, envKeys)
		env := &Env{Shell: true, Vaults: c.names(t, []string{"env"}, "vaults", clientcaps.Current().RecipeVaults, ValidName, "a vault name is lowercase letters, digits and -, like \"vaults\": [\"canary-env\"]")}
		if _, ok := t["vaults"]; !ok {
			c.at([]string{"env"}, false, "\"env\" needs \"vaults\", like \"vaults\": [\"canary-env\"]")
		}
		if v, ok := t["shell"]; ok {
			b, isBool := v.(bool)
			if !isBool {
				c.at([]string{"env", "shell"}, true, "shell must be true or false.")
			}
			env.Shell = b
		}
		r.Env = env
	}
	if t, ok := c.table(raw, "config"); ok {
		c.unknown([]string{"config"}, t, configKeys)
		repo := c.str(t, []string{"config"}, "repository")
		if repo == "" {
			c.at([]string{"config"}, false, "\"config\" needs \"repository\", like \"repository\": \"dotfiles\"")
		}
		r.Config = &Config{Repository: repo, OnConflict: c.str(t, []string{"config"}, "on_conflict")}
		if r.Config.OnConflict != "" && !configsync.ConflictRule(r.Config.OnConflict).Valid() {
			c.at([]string{"config", "on_conflict"}, true, "on_conflict is \"ask\" or \"repository_wins\", not %q.", r.Config.OnConflict)
		}
	}
	for i, t := range c.objects(raw, "tunnels", clientcaps.Current().RecipeTunnels) {
		path := []string{"tunnels", strconv.Itoa(i)}
		tunnel := c.tunnel(path, t)
		if slices.ContainsFunc(r.Tunnels, func(other Tunnel) bool { return other.Key() == tunnel.Key() }) {
			c.at(path, false, "this tunnel is in the list twice; keep one, with everyone who may open it in its \"allow\".")
		}
		r.Tunnels = append(r.Tunnels, tunnel)
	}
	names := map[string]bool{}
	for i, t := range c.objects(raw, "services", MaxServices) {
		path := []string{"services", strconv.Itoa(i)}
		svc := c.service(path, t)
		if svc.Name != "" && names[svc.Name] {
			c.at(append(path, "name"), true, "two services are named %q; each name is used once per machine.", svc.Name)
		}
		names[svc.Name] = true
		r.Services = append(r.Services, svc)
	}
	r.ExitNode = c.boolean(raw, nil, "exit_node")
	if len(c.errs) > 0 {
		sort.SliceStable(c.errs, func(i, j int) bool { return c.errs[i].Line < c.errs[j].Line })
		return Recipe{}, c.errs
	}
	return r, nil
}

func (c *checker) reach(path []string, t map[string]any) policy.ScopeEntry {
	c.unknown(path, t, reachKeys)
	var e policy.ScopeEntry
	for _, key := range []string{"dst", "allow"} {
		list, ok := c.strings(t, path, key)
		if !ok {
			continue
		}
		if len(list) == 0 {
			c.at(append(path, key), true, "%s needs at least one entry.", key)
		}
		if key == "dst" {
			e.Dst = list
			continue
		}
		e.Allow = list
		actions := append(slices.Clone(policy.MachineActions), policy.ENVActions...)
		for _, a := range list {
			if a != "*" && !slices.Contains(actions, a) {
				hint := ""
				if s := jsonfile.Suggest(a, actions); s != "" {
					hint = fmt.Sprintf(" Did you mean %q?", s)
				}
				c.at(append(path, key), true, "allow has unknown action %q.%s Actions: pb policy schema", a, hint)
			}
		}
	}
	for _, key := range []string{"dst", "allow"} {
		if _, ok := t[key]; !ok {
			c.at(path, false, "a reach entry needs %q, like %s", key, map[string]string{"dst": `"dst": ["tag:ci"]`, "allow": `"allow": ["exec"]`}[key])
		}
	}
	if v, ok := t["ports"]; ok {
		raw, _ := json.Marshal(v)
		if err := json.Unmarshal(raw, &e.Ports); err != nil || len(e.Ports) == 0 || !validPorts(e.Ports) {
			c.at(append(path, "ports"), true, `ports is a list of ports or ranges, like "ports": [5432, "8000-8100"].`)
		} else if !slices.Equal(e.Allow, []string{policy.ActionPrivateAccess}) {
			c.at(append(path, "ports"), false, `ports apply only when allow is exactly ["private_access"].`)
		}
	}
	return e
}

func validPorts(ports []policy.PortRange) bool {
	for _, p := range ports {
		if p.From < 1 || p.To > 65535 || p.From > p.To {
			return false
		}
	}
	return true
}

func (c *checker) tunnel(path []string, t map[string]any) Tunnel {
	c.unknown(path, t, append(slices.Clone(tunnelKeys), slices.Collect(maps.Keys(tunnelInstead))...))
	for _, key := range slices.Sorted(maps.Keys(tunnelInstead)) {
		if _, ok := t[key]; ok {
			c.at(append(path, key), false, "unknown key %q. Write %s.", key, tunnelInstead[key])
		}
	}
	var x Tunnel
	x.Name = c.str(t, path, "name")
	if x.Name != "" && !ValidName(x.Name) {
		c.at(append(path, "name"), true, "a tunnel name is lowercase letters, digits and -, up to 63 characters.")
	}
	x.Target, x.Access = c.str(t, path, "target"), c.str(t, path, "access")
	switch _, ok := t["target"]; {
	case !ok:
		c.at(path, false, "a tunnel needs \"target\": a port, a host and port, or an address, like \"target\": \"3000\".")
	case x.Target != "" && !validTunnelTarget(x.Target):
		c.at(append(path, "target"), true, "target is a port (3000), a host and port (192.168.1.10:8080) or an address with its port (http, https, h2c, tcp, udp or unix, like https://localhost:8443), without a path.")
	}
	if x.Access != "" && !slices.Contains(accessModes, x.Access) {
		c.at(append(path, "access"), true, "access is \"public\" (anyone with the link), \"team\" or \"private\", not %q.", x.Access)
	}
	access := x.Access
	c.people(path, t, &x)
	x.Subdomain = c.str(t, path, "subdomain")
	switch {
	case x.Subdomain == "":
	case !subdomainPattern.MatchString(x.Subdomain):
		c.at(append(path, "subdomain"), true, "a subdomain is 3 to 63 lowercase letters, digits and -, not starting or ending with -.")
	}
	x.Domain, x.HostHeader = c.str(t, path, "domain"), c.str(t, path, "host_header")
	if x.Domain != "" {
		host, _, err := tlscertwire.NormalizeHostname(x.Domain)
		if err != nil {
			c.at(append(path, "domain"), true, "domain is a full host name, such as app.example.com.")
		}
		x.Domain = host
	}
	if validTunnelTarget(x.Target) {
		choice, why := tunnelrouterules.NewTunnel{Scheme: x.scheme(), Access: access, People: len(x.Allow) > 0, Subdomain: x.Subdomain != "", Domain: t["domain"] != nil, HostHeader: x.HostHeader}.Problem()
		if choice != "" {
			c.at(append(path, choice), false, "%s.", why)
		}
	}
	x.TTL, _ = c.duration(t, path, "ttl", `"2h" or "7d" (1m to 365d)`, time.Minute, MaxLifetime)
	return x
}

// people reads who else may open a private web tunnel. A list makes the tunnel private, as pb tunnel create --allow does.
func (c *checker) people(path []string, t map[string]any, x *Tunnel) {
	list, ok := c.strings(t, path, "allow")
	if !ok {
		return
	}
	var err error
	at := append(slices.Clone(path), "allow")
	switch x.Allow, err = viewerallow.Canonical(list); {
	case err != nil:
		c.at(at, true, "allow is a list of email addresses and *@domain entries: %s.", strings.TrimPrefix(err.Error(), viewerallow.ErrInvalid.Error()+": "))
	case x.Access != "" && x.Access != policy.AccessPrivate:
		c.at(at, false, "allow names the people of a private tunnel: write \"access\": \"private\", or leave access out.")
	}
	x.Access = policy.AccessPrivate
}

// validTunnelTarget is what pb tunnel create accepts: a port, or an address with its port; host:port alone is http.
func validTunnelTarget(target string) bool {
	port, origin := Tunnel{Target: target}.Origin()
	if origin == "" {
		return port >= 1 && port <= 65535 && strconv.Itoa(port) == target
	}
	scheme, address, _ := strings.Cut(origin, "://")
	switch scheme {
	case "unix":
		return strings.HasPrefix(address, "/") && pathpkg.Clean(address) == address && strings.TrimSpace(address) == address && !strings.ContainsAny(address, "\x00\r\n\t@?#")
	case "http", "https", "h2c", "tcp", "udp":
	default:
		return false
	}
	host, portText, err := net.SplitHostPort(address)
	n, portErr := strconv.Atoi(portText)
	return err == nil && portErr == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == portText && connectorprotocol.ValidOriginHostName(host)
}

// service checks one services entry with the same rules as pb service publish and stores it canonical, with the
// name filled in: a recipe that parses publishes on every machine.
func (c *checker) service(path []string, t map[string]any) Service {
	c.unknown(path, t, serviceKeys)
	x := Service{Target: c.str(t, path, "target"), Name: c.str(t, path, "name")}
	if _, ok := t["target"]; !ok {
		c.at(path, false, "a service needs \"target\": a port, a LAN address or name, or a LAN range, like \"target\": \"192.168.1.10\".")
		return x
	}
	kind, _, target, err := machineservices.ParseTarget(x.Target)
	switch {
	case errors.Is(err, machineservices.ErrTargetRefused):
		c.at(append(path, "target"), true, "target %q is never a LAN service: loopback, link-local, cloud metadata, multicast and broadcast addresses and .local, .lan or single-label names are refused.", x.Target)
		return x
	case err != nil:
		c.at(append(path, "target"), true, "target is a port (3000), an IP address, a DNS name like nas.home.example, or a range like 10.0.0.0/24 (IPv4 /16 to /32, IPv6 /48 to /128).")
		return x
	}
	if kind != machineservices.KindPort {
		x.Target = target
		if ports, ok := t["ports"]; ok && !readPorts(ports, &x.Ports) {
			c.at(append(path, "ports"), true, "ports is a list of ports and ranges, like \"ports\": [22, 80, \"8000-8100\", \"53/udp\"] (at most 128 ranges and 1024 ports); there is no \"all\".")
		}
	} else if t["ports"] != nil {
		c.at(append(path, "ports"), true, "ports apply to a LAN host or range; a port service has no ports.")
	}
	if x.Name == "" {
		x.Name = machineservices.DefaultName(kind, target, nil)
	}
	switch {
	case x.Name == "":
		c.at(path, false, "a port service needs \"name\", like \"name\": \"app\".")
	case !machineservices.ValidPortName(x.Name):
		c.at(append(path, "name"), true, "a service name is one lowercase DNS label that is not a number: letters, digits and -, at most 63.")
	}
	return x
}

func readPorts(v any, into *machineservices.PortList) bool {
	raw, _ := json.Marshal(v)
	if json.Unmarshal(raw, into) != nil {
		return false
	}
	ports, err := machineservices.CanonicalPorts(string(*into))
	*into = machineservices.PortList(ports)
	return err == nil && ports != ""
}

// unknown reports keys outside known, suggesting the closest one.
func (c *checker) unknown(path []string, t map[string]any, known []string) {
	keys := make([]string, 0, len(t))
	for k := range t {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if slices.Contains(known, k) {
			continue
		}
		hint := ""
		if s := jsonfile.Suggest(k, known); s != "" {
			hint = fmt.Sprintf(" Did you mean %q?", s)
		}
		c.at(append(slices.Clone(path), k), false, "unknown key %q.%s", k, hint)
	}
}

func (c *checker) table(raw map[string]any, key string) (map[string]any, bool) {
	v, ok := raw[key]
	if !ok {
		return nil, false
	}
	t, isTable := v.(map[string]any)
	if !isTable {
		c.at([]string{key}, true, "%s must be an object: write {...} after \"%s\":.", key, key)
		return nil, false
	}
	return t, true
}

// objects reads a list of objects, at most max.
func (c *checker) objects(raw map[string]any, key string, max int) []map[string]any {
	v, ok := raw[key]
	if !ok {
		return nil
	}
	list, isList := v.([]any)
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		t, isObject := item.(map[string]any)
		if !isObject {
			isList = false
			break
		}
		out = append(out, t)
	}
	if !isList {
		c.at([]string{key}, true, "%s must be a list of objects: write [{...}, {...}].", key)
		return nil
	}
	if len(out) > max {
		c.at([]string{key}, true, "a recipe has at most %d %s entries.", max, key)
		return nil
	}
	return out
}

func (c *checker) strings(t map[string]any, path []string, key string) ([]string, bool) {
	v, ok := t[key]
	if !ok {
		return nil, false
	}
	list, isList := v.([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		s, isString := item.(string)
		if !isString {
			isList = false
			break
		}
		out = append(out, s)
	}
	if !isList {
		c.at(append(slices.Clone(path), key), true, "%s must be a list of names, like \"%s\": [\"a\", \"b\"].", key, key)
		return nil, false
	}
	return out, true
}

func (c *checker) names(t map[string]any, path []string, key string, max int, valid func(string) bool, rule string) []string {
	list, ok := c.strings(t, path, key)
	if !ok {
		return nil
	}
	if len(list) > max {
		c.at(append(slices.Clone(path), key), true, "%s has %d entries; the limit is %d.", key, len(list), max)
	}
	for _, s := range list {
		if !valid(s) {
			c.at(append(slices.Clone(path), key), true, "%q is not valid: %s.", s, rule)
		}
	}
	slices.Sort(list)
	return slices.Compact(list)
}

func (c *checker) str(t map[string]any, path []string, key string) string {
	v, ok := t[key]
	if !ok {
		return ""
	}
	s, isString := v.(string)
	if !isString || s == "" || len(s) > 253 {
		c.at(append(slices.Clone(path), key), true, "%s must be a non-empty string in quotes.", key)
	}
	return s
}

func (c *checker) boolean(t map[string]any, path []string, key string) bool {
	v, ok := t[key]
	if !ok {
		return false
	}
	b, isBool := v.(bool)
	if !isBool {
		c.at(append(slices.Clone(path), key), true, "%s must be true or false.", key)
	}
	return b
}

// duration checks an optional duration in [min, max]; ok is false when it is absent or invalid.
func (c *checker) duration(t map[string]any, path []string, key, example string, min, max time.Duration) (string, bool) {
	v, present := t[key]
	if !present {
		return "", false
	}
	s, _ := v.(string)
	d, ok := ParseDuration(s)
	if key == "expires" && ok && d > max {
		return s, true // reported with its own text by the caller
	}
	if !ok || d < min || d > max {
		c.at(append(slices.Clone(path), key), true, "%s must be a duration like %s.", key, example)
		return "", false
	}
	return s, true
}

func integer(v any) (int64, bool) {
	n, isNumber := v.(json.Number)
	if !isNumber {
		return 0, false
	}
	i, err := n.Int64()
	return i, err == nil
}
