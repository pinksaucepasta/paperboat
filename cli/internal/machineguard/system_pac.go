package machineguard

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

// Safari and every other program on the system's own networking do not read the PAC: one system process, which runs as
// root, reads it for the programs of all users. It is served one PAC that sends what any user's PAC proxies to the
// guard's own proxy. That one sees whose program connects: a user with a PAC goes to that user's proxy, anyone else directly.

// SystemProxyPort is the loopback port of the guard's proxy.
const SystemProxyPort = LeasePACPort - 1

var systemProxyAddress = "127.0.0.1:" + strconv.Itoa(SystemProxyPort)

// ownPACForm is the text hostd writes (privatetunnelproxy.renderPAC, exitnode's rules), § for a name or network and ¶ for the
// proxy. Any user can register a PAC, and here it decides for the programs of the others: nothing else gets in.
var ownPACForm = lazyre.New("^" + pacForm("function FindProxyForURL(url, host) {\n"+
	"  host = host.toLowerCase().replace(/\\.$/, '').replace(/^\\[|\\]$/g, '');\n"+
	"  var proxy = ¶;\n") +
	"(?:" + pacForm("  if (host === §) return ¶;\n") + "|" +
	pacForm("  if (dnsDomainIs(host, '.' + §) && dnsDomainLevels(host) === dnsDomainLevels(§) + 1) return ¶;\n") + ")*" +
	"(?:(?:" + pacForm("  var exitHost = host.toLowerCase().replace(/\\.+$/, '').replace(/^\\[|\\]$/g, '');\n"+
	"  if (/^(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])(\\.(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])){3}$/.test(exitHost)) {\n") +
	"(?:" + pacForm("    if (isInNet(exitHost, §, §)) return 'DIRECT';\n") + ")*" +
	pacForm("  } else if (exitHost.indexOf(':') >= 0) {\n"+
		"    exitHost = exitHost.replace(/%.*$/, '');\n"+
		"    if (/^(::|[0-9a-f]{1,2}:|0[0-9a-f]{2}:|00[0-9a-f]{2}:)/.test(exitHost) || /^2002:/.test(exitHost) || /^f[cd][0-9a-f]{2}:/.test(exitHost) || /^fe[89ab][0-9a-f]:/.test(exitHost) || /^ff[0-9a-f]{2}:/.test(exitHost)) return 'DIRECT';\n") +
	"(?:" + pacForm("    if (typeof isInNetEx === 'function' && isInNetEx(exitHost, §)) return 'DIRECT';\n") + ")*" +
	pacForm("  } else {\n"+
		"    if (isPlainHostName(exitHost) || /(^|\\.)(0x[0-9a-f]*|[0-9]+)$/.test(exitHost)) return 'DIRECT';\n") +
	"(?:" + pacForm("    if (exitHost === § || dnsDomainIs(exitHost, §)) return 'DIRECT';\n") + ")*" +
	pacForm("  }\n") + ")?" + pacForm("  return proxy;\n") + ")?" +
	pacForm("  return 'DIRECT';\n}\n") + "$")

func pacForm(text string) string {
	return strings.NewReplacer("§", `"[0-9A-Za-z._:/-]*"`, "¶", `"PROXY 127\.0\.0\.1:[0-9]+"`).Replace(regexp.QuoteMeta(text))
}

// SystemPAC sends to the guard's proxy every host one of bodies proxies. A body hostd does not write is left out.
func SystemPAC(bodies []string) string {
	var functions, calls strings.Builder
	for i, body := range bodies {
		if !ownPACForm.MatchString(body) {
			continue
		}
		body = proxyAddress.ReplaceAllString(body, "PROXY "+systemProxyAddress)
		functions.WriteString(strings.Replace(body, "function FindProxyForURL(", fmt.Sprintf("function user%d(", i), 1))
		fmt.Fprintf(&calls, "  if (user%d(url, host) !== 'DIRECT') return 'PROXY %s';\n", i, systemProxyAddress)
	}
	if calls.Len() == 0 {
		return directPAC
	}
	return functions.String() + "function FindProxyForURL(url, host) {\n" + calls.String() + "  return 'DIRECT';\n}\n"
}

// pacUsers is the users with a PAC, also one whose daemon is away (keptPAC). Called under g.mu.
func (g *guardServer) pacUsers() map[string]bool {
	users := map[string]bool{}
	for _, r := range g.leasePAC {
		users[g.connections[r.conn]] = true
	}
	if g.cfg.StateDir != "" {
		kept, _ := filepath.Glob(g.keptPAC("*")) // the pattern is well-formed
		for _, path := range kept {
			users[strings.TrimPrefix(path, g.keptPAC(""))] = true
		}
	}
	return users
}

// systemPAC is SystemPAC of every user's PAC. Called under g.mu.
func (g *guardServer) systemPAC() string {
	var bodies []string
	for uid := range g.pacUsers() {
		bodies = append(bodies, g.userPAC(uid))
	}
	slices.Sort(bodies) // the same users, the same PAC
	return SystemPAC(slices.Compact(bodies))
}
