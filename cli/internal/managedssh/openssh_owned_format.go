package managedssh

import (
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// The Paperboat-owned OpenSSH fragment (~/.ssh/paperboat_config) has one format on every platform:
//
//	# BEGIN paperboat-managed-ssh-v1
//	Host <alias>.<ending> ...             one group per machine, naming it under every ending (sshnames.Endings)
//	    Port <n>
//	Match host <alias>.<ending>,... user "<setup user>" !exec "printenv <ready variable>" exec "<pb> __ssh-certificate --host <alias>.<canonical ending>"
//	Match host <alias>.<ending>,... user "<setup user>"
//	    IdentityAgent "<pb agent>"        the managed key is offered only to the user who set pb up
//	    IdentityFile "<public key file>"
//	    CertificateFile "<certificate>"   a certificate for this machine, fetched or renewed by the exec above
//	    IdentitiesOnly yes
//	    BatchMode yes
//	    PasswordAuthentication no
//	    KbdInteractiveAuthentication no
//	Host *.*.<ending> ... *.<alias>.<other domain> ...
//	                                      published LAN hosts: transport only, the user's own known_hosts
//	    ProxyCommand ...
//	    KnownHostsCommand ...             the key the user accepted under another ending (LANKnownHosts)
//	Host <service>.<ending> ...           LAN hosts named without a machine: the same rules, by name
//	    ProxyCommand ... --service
//	    KnownHostsCommand ... --service
//	Host *.<ending> ... <alias>.<other domain> ... !*.*.<ending> ... !<service>.<ending> ...
//	                                      machines: transport and host-key trust for every user
//	    ProxyCommand ...
//	    KnownHostsCommand ...
//	    StrictHostKeyChecking yes
//	    ...
//	# END paperboat-managed-ssh-v1
//
// The machines' other domains (sshnames.Endings.WithDomains) name each machine: its other names are the user's own hosts.
//
// Any other OS user reaches the machine over the same ProxyCommand and authenticates with their own
// key, agent or password: nothing here forces or offers the managed key to them.
type ownedOpenSSH struct {
	Targets []OpenSSHAliasTarget
	// ShortHosts are the LAN hosts reached as <name>.<ending>, none of them a machine's name.
	ShortHosts        []string
	ProxyCommand      string
	KnownHostsCommand string
	// LANKnownHostsCommand answers for published LAN hosts only.
	LANKnownHostsCommand string
	Agent                string
	Identity             string
	// CertificateCommand runs before each managed connection of a plain ssh (Match exec, so before OpenSSH loads the
	// certificate file; a ProxyCommand runs too late) and keeps that machine's certificate file fresh. `pb ssh` fetches
	// the certificate itself and skips it (certificateHelperSkip).
	CertificateCommand string
}

// maxOpenSSHConfigSize bounds each file pb reads in ~/.ssh. A thousand machines are about 2 MB, and the transaction journal
// holds the fragment twice, encoded.
const maxOpenSSHConfigSize = 32 << 20

// CanonicalizeHostname no: with it on, OpenSSH parses the config a second time (its final pass) and runs the Match exec
// certificate helper again, a whole pb process per connection (P-15: 0.7-1.4 s); Tailscale turns it off for its own
// ssh too (~/ref/tailscale/cmd/tailscale/cli/ssh.go:114, tailscale#10348).
const ownedOpenSSHTransport = "    StrictHostKeyChecking yes\n    CheckHostIP no\n    UserKnownHostsFile none\n    GlobalKnownHostsFile none\n    CanonicalizeHostname no\n"

const ownedOpenSSHManagedAuth = "    IdentitiesOnly yes\n    BatchMode yes\n    PasswordAuthentication no\n    KbdInteractiveAuthentication no\n"

func quoteOpenSSHPath(value string) string {
	return "\"" + strings.ReplaceAll(value, "\\", "\\\\") + "\""
}

func unquoteOpenSSHPath(line, prefix string) (string, bool) {
	if !strings.HasPrefix(line, prefix+"\"") || !strings.HasSuffix(line, "\"") {
		return "", false
	}
	encoded := strings.TrimSuffix(strings.TrimPrefix(line, prefix+"\""), "\"")
	if encoded == "" || strings.ContainsRune(encoded, '"') {
		return "", false
	}
	decoded := strings.ReplaceAll(encoded, `\\`, `\`)
	return decoded, strings.ReplaceAll(decoded, `\`, `\\`) == encoded
}

// ManagedIdentityArguments are the fragment's managed-key options as OpenSSH command-line options. A connection
// that overrides Hostname needs them there: `Match host` compares the overridden name (ssh_config(5)), so the
// fragment's Match group, which offers the managed key, never applies to it; its caller fetches the certificate.
func ManagedIdentityArguments(agent, identity, certificate string) []string {
	return []string{"-o", "IdentityAgent=" + quoteOpenSSHPath(agent), "-o", "IdentityFile=" + quoteOpenSSHPath(identity), "-o", "CertificateFile=" + quoteOpenSSHPath(certificate)}
}

// KnownHostsFileArguments make OpenSSH read a connection's host keys from path instead of running the fragment's
// KnownHostsCommand (one more pb process per connection).
func KnownHostsFileArguments(path string) []string {
	return []string{"-o", "KnownHostsCommand=none", "-o", "UserKnownHostsFile=" + quoteOpenSSHPath(path)}
}

// ManagedCertificatePath is where this computer keeps its managed SSH certificate for one machine alias.
func ManagedCertificatePath(home, alias string) string {
	return managedCertificatePathIn(filepath.Join(home, ".ssh"), alias)
}

func managedCertificatePathIn(sshDirectory, alias string) string {
	return filepath.Join(sshDirectory, "paperboat-managed-ssh-certs", alias+"-cert.pub")
}

// certificateMatchCommand is the Match exec argument for host; validCertificateCommand keeps it one quoted token.
func certificateMatchCommand(command, host string) string {
	return "exec \"" + command + " __ssh-certificate --host " + host + "\""
}

// certificateHelperSkip is the Match criterion that skips the certificate helper for a connection `pb ssh` started: pb ssh
// made the certificate file fresh in its own process and set CertificateReadyEnvironment, so OpenSSH starts no second pb
// (P-15: each helper is a cold pb process). The managed options sit in their own Match group, which applies either way.
// A plain ssh has no such variable and runs the helper, so its first connection and one after the certificate expired
// still get a certificate (the daemon renews only certificates in use). Windows has no printenv, and pb ssh there
// connects to 127.0.0.1, which no `Match host` group matches, so it has no skip.
func certificateHelperSkip(alias string) string {
	if runtime.GOOS == "windows" {
		return ""
	}
	return "!exec \"printenv " + CertificateReadyEnvironment(alias) + "\" "
}

// CertificateReadyEnvironment names the variable `pb ssh` sets for its OpenSSH once alias's certificate file is fresh. It
// carries the alias so an ssh OpenSSH starts for another machine (ProxyJump) still runs that machine's helper.
func CertificateReadyEnvironment(alias string) string {
	return "PAPERBOAT_SSH_CERTIFICATE_READY_" + strings.ReplaceAll(strings.ToLower(alias), "-", "_")
}

func validCertificateCommand(command string) bool {
	return command != "" && !strings.ContainsAny(command, "\"\r\n\x00%")
}

// matchUserPattern is the `Match user` pattern list for a registered account: the account as registered and, for an
// AnyCaseUser target, its lowercase and uppercase spellings and those with a capital first letter and at most one more
// ("Tester", "JohnSmith"): OpenSSH has no case-insensitive pattern, and "?" for each letter would take other accounts of
// the same length. Two capitals anywhere would be 210 spellings of a long name, 9 KB for each machine.
func matchUserPattern(target OpenSSHAliasTarget) string {
	patterns := []string{target.User}
	if target.AnyCaseUser {
		lower := strings.ToLower(target.User)
		add := func(spelling string) {
			if !slices.Contains(patterns, spelling) {
				patterns = append(patterns, spelling)
			}
		}
		add(lower)
		add(strings.ToUpper(target.User))
		letters := []rune(lower)
		for second := range letters {
			spelling := slices.Clone(letters)
			spelling[0], spelling[second] = unicode.ToUpper(spelling[0]), unicode.ToUpper(spelling[second])
			add(string(spelling))
		}
	}
	return strings.Join(patterns, ",")
}

// prefixed puts prefix before every ending, for a Host line.
func prefixed(prefix string, endings sshnames.Endings) string {
	return prefix + strings.Join(endings.All(), " "+prefix)
}

// domainHosts puts prefix before every machine under the other domains, for the end of a Host line.
func domainHosts(prefix string, endings sshnames.Endings) string {
	var hosts strings.Builder
	for _, domain := range endings.Domains() {
		for _, machine := range domain.Machines {
			hosts.WriteString(" " + prefix + machine + "." + domain.Name)
		}
	}
	return hosts.String()
}

// shortHostPatterns are the Host patterns of the short names, and the same negated. machines has the canonical names of the
// machines: one of those as a LAN host would take a machine's pinned host keys away.
func shortHostPatterns(endings sshnames.Endings, names []string, machines map[string]struct{}) (hosts, negated string, err error) {
	for _, name := range names {
		canonical, nameErr := AliasHost(name, endings.Canonical())
		if _, machine := machines[canonical]; nameErr != nil || machine || allDigits(name) {
			return "", "", ErrOpenSSHConfigConflict
		}
		for _, host := range endings.Hosts(name) {
			hosts, negated = hosts+" "+host, negated+" !"+host
		}
	}
	return hosts, negated, nil
}

// formatOwnedOpenSSH renders the fragment. Callers validate the inputs first.
func formatOwnedOpenSSH(endings sshnames.Endings, owned ownedOpenSSH) ([]byte, error) {
	var out strings.Builder
	out.WriteString(openSSHBeginMarker + "\n")
	seen := make(map[string]struct{}, len(owned.Targets))
	for _, target := range owned.Targets {
		canonical, err := AliasHost(target.Alias, endings.Canonical())
		if err != nil || target.Port == 0 || !ValidUsername(target.User) || !validCertificateCommand(owned.CertificateCommand) {
			return nil, ErrOpenSSHConfigConflict
		}
		if _, exists := seen[canonical]; exists {
			return nil, ErrOpenSSHConfigConflict
		}
		seen[canonical] = struct{}{}
		hosts := endings.Hosts(strings.TrimSuffix(canonical, "."+endings.Canonical()))
		matched := strings.Join(hosts, ",")
		users := matchUserPattern(target)
		fmt.Fprintf(&out, "Host %s\n    Port %d\nMatch host %s user \"%s\" %s%s\n", strings.Join(hosts, " "), target.Port, matched, users, certificateHelperSkip(target.Alias), certificateMatchCommand(owned.CertificateCommand, canonical))
		fmt.Fprintf(&out, "Match host %s user \"%s\"\n", matched, users)
		out.WriteString("    IdentityAgent " + quoteOpenSSHPath(owned.Agent) + "\n")
		out.WriteString("    IdentityFile " + quoteOpenSSHPath(owned.Identity) + "\n")
		out.WriteString("    CertificateFile " + quoteOpenSSHPath(managedCertificatePathIn(filepath.Dir(owned.Identity), target.Alias)) + "\n")
		out.WriteString(ownedOpenSSHManagedAuth)
	}
	out.WriteString("Host " + prefixed("*.*.", endings) + domainHosts("*.", endings) + "\n    ProxyCommand " + owned.ProxyCommand + "\n")
	out.WriteString("    KnownHostsCommand " + owned.LANKnownHostsCommand + "\n")
	shortHosts, notShort, err := shortHostPatterns(endings, owned.ShortHosts, seen)
	if err != nil {
		return nil, err
	}
	if shortHosts != "" {
		out.WriteString("Host" + shortHosts + "\n    ProxyCommand " + owned.ProxyCommand + ServiceArgument + "\n")
		out.WriteString("    KnownHostsCommand " + owned.LANKnownHostsCommand + ServiceArgument + "\n")
	}
	// Prior art: teleport/lib/config/openssh/openssh.go:59 (`Host *.<cluster> !<proxy>` excludes hosts by negation).
	out.WriteString("Host " + prefixed("*.", endings) + domainHosts("", endings) + " " + prefixed("!*.*.", endings) + notShort + "\n")
	out.WriteString("    ProxyCommand " + owned.ProxyCommand + "\n")
	out.WriteString("    KnownHostsCommand " + owned.KnownHostsCommand + "\n")
	out.WriteString(ownedOpenSSHTransport)
	out.WriteString(openSSHEndMarker + "\n")
	return []byte(out.String()), nil
}

// parseOwnedOpenSSH reads a fragment in the current format and accepts it only when rendering what
// was read gives back exactly the same bytes, so no line outside the format can pass.
func parseOwnedOpenSSH(value []byte, endings sshnames.Endings) (ownedOpenSSH, bool) {
	lines := strings.Split(strings.TrimSuffix(string(value), "\n"), "\n")
	var owned ownedOpenSSH
	index, lanHosts := 1, "Host "+prefixed("*.*.", endings)+domainHosts("*.", endings)
	for index+10 < len(lines) && strings.HasPrefix(lines[index], "Host ") && lines[index] != lanHosts {
		first, _, _ := strings.Cut(strings.TrimPrefix(lines[index], "Host "), " ")
		alias, err := ParseAliasHost(first, endings)
		port, portErr := strconv.ParseUint(strings.TrimPrefix(lines[index+1], "    Port "), 10, 16)
		prefix, execPrefix, execSuffix := "Match host "+strings.Join(endings.Hosts(alias), ",")+" user \"", "\" "+certificateHelperSkip(alias)+"exec \"", " __ssh-certificate --host "+alias+"."+endings.Canonical()+"\""
		users, command, execOK := strings.Cut(strings.TrimPrefix(lines[index+2], prefix), execPrefix)
		if err != nil || portErr != nil || !strings.HasPrefix(lines[index+1], "    Port ") || !strings.HasPrefix(lines[index+2], prefix) || !execOK || !strings.HasSuffix(command, execSuffix) {
			return ownedOpenSSH{}, false
		}
		user, _, anyCase := strings.Cut(users, ",")
		agent, agentOK := unquoteOpenSSHPath(lines[index+4], "    IdentityAgent ")
		identity, identityOK := unquoteOpenSSHPath(lines[index+5], "    IdentityFile ")
		if !agentOK || !identityOK {
			return ownedOpenSSH{}, false
		}
		if len(owned.Targets) == 0 {
			owned.Agent, owned.Identity, owned.CertificateCommand = agent, identity, strings.TrimSuffix(command, execSuffix)
		}
		owned.Targets = append(owned.Targets, OpenSSHAliasTarget{Alias: alias, User: user, Port: uint16(port), AnyCaseUser: anyCase})
		index += 11
	}
	if index+6 >= len(lines) || lines[index] != lanHosts || !strings.HasPrefix(lines[index+2], "    KnownHostsCommand ") {
		return ownedOpenSSH{}, false
	}
	owned.LANKnownHostsCommand = strings.TrimPrefix(lines[index+2], "    KnownHostsCommand ")
	proxy := strings.TrimPrefix(lines[index+1], "    ProxyCommand ")
	index += 3
	if lines[index+1] == "    ProxyCommand "+proxy+ServiceArgument && index+5 < len(lines) {
		for _, host := range strings.Fields(lines[index])[1:] {
			name, err := ParseShortServiceHost(host, endings)
			if err != nil {
				return ownedOpenSSH{}, false
			}
			if !slices.Contains(owned.ShortHosts, name) {
				owned.ShortHosts = append(owned.ShortHosts, name)
			}
		}
		index += 3
	}
	if !strings.HasPrefix(lines[index+1], "    ProxyCommand ") || !strings.HasPrefix(lines[index+2], "    KnownHostsCommand ") {
		return ownedOpenSSH{}, false
	}
	owned.ProxyCommand = strings.TrimPrefix(lines[index+1], "    ProxyCommand ")
	owned.KnownHostsCommand = strings.TrimPrefix(lines[index+2], "    KnownHostsCommand ")
	rendered, err := formatOwnedOpenSSH(endings, owned)
	if err != nil || string(rendered) != string(value) {
		return ownedOpenSSH{}, false
	}
	return owned, true
}

// ownedOpenSSHIdentityMatches reports whether the installed fragment offers exactly this agent and
// public key file (every machine group names the same pair).
func ownedOpenSSHIdentityMatches(owned ownedOpenSSH, agent, identity string) bool {
	return len(owned.Targets) == 0 || owned.Agent == agent && owned.Identity == identity
}
