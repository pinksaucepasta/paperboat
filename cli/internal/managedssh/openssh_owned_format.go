package managedssh

import (
	"fmt"
	"net/netip"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The Paperboat-owned OpenSSH fragment (~/.ssh/paperboat_config) has one format on every platform:
//
//	# BEGIN paperboat-managed-ssh-v1
//	Host <alias>.<domain>                 one group per machine
//	    Port <n>
//	Match host <alias>.<domain> user "<setup user>" !exec "printenv <ready variable>" exec "<pb> __ssh-certificate --host <alias>.<domain>"
//	Match host <alias>.<domain> user "<setup user>"
//	    IdentityAgent "<pb agent>"        the managed key is offered only to the user who set pb up
//	    IdentityFile "<public key file>"
//	    CertificateFile "<certificate>"   a certificate for this machine, fetched or renewed by the exec above
//	    IdentitiesOnly yes
//	    BatchMode yes
//	    PasswordAuthentication no
//	    KbdInteractiveAuthentication no
//	Host *.*.<domain>                     published LAN host services: transport only, the user's own known_hosts
//	    ProxyCommand ...
//	Match host "<ip patterns>" !exec "<pb> __ssh-proxy --host %h --direct-check <prefixes>"   only with subnets
//	    ProxyCommand ...                  addresses inside published subnets (see lanMatchLine)
//	Host *.<domain> !*.*.<domain>         machines: transport and host-key trust for every user
//	    ProxyCommand ...
//	    KnownHostsCommand ...
//	    StrictHostKeyChecking yes
//	    ...
//	# END paperboat-managed-ssh-v1
//
// Any other OS user reaches the machine over the same ProxyCommand and authenticates with their own
// key, agent or password: nothing here forces or offers the managed key to them.
type ownedOpenSSH struct {
	Targets           []OpenSSHAliasTarget
	ProxyCommand      string
	KnownHostsCommand string
	Agent             string
	Identity          string
	// CertificateCommand runs before each managed connection of a plain ssh (Match exec, so before OpenSSH loads the
	// certificate file; a ProxyCommand runs too late) and keeps that machine's certificate file fresh. `pb ssh` fetches
	// the certificate itself and skips it (certificateHelperSkip).
	CertificateCommand string
	// LANPrefixes are the published subnets the viewer may reach, canonical, sorted and unique.
	LANPrefixes []netip.Prefix
}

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
// AnyCaseUser target, its lowercase, uppercase and capitalized spellings (the ones people type). shortcut: a mixed
// spelling such as "tester" is not covered; OpenSSH has no case-insensitive pattern, upgrade only if one appears.
func matchUserPattern(target OpenSSHAliasTarget) string {
	patterns := []string{target.User}
	if target.AnyCaseUser {
		lower := strings.ToLower(target.User)
		for _, spelling := range []string{lower, strings.ToUpper(target.User), capitalized(lower)} {
			if !slices.Contains(patterns, spelling) {
				patterns = append(patterns, spelling)
			}
		}
	}
	return strings.Join(patterns, ",")
}

// capitalized upper-cases the first letter, not the first byte: a name can start with a multi-byte letter.
func capitalized(value string) string {
	first, size := utf8.DecodeRuneInString(value)
	return string(unicode.ToUpper(first)) + value[size:]
}

// formatOwnedOpenSSH renders the fragment. Callers validate the inputs first.
func formatOwnedOpenSSH(domain string, owned ownedOpenSSH) ([]byte, error) {
	var out strings.Builder
	out.WriteString(openSSHBeginMarker + "\n")
	seen := make(map[string]struct{}, len(owned.Targets))
	for _, target := range owned.Targets {
		host, err := AliasHost(target.Alias, domain)
		if err != nil || target.Port == 0 || !ValidUsername(target.User) || !validCertificateCommand(owned.CertificateCommand) {
			return nil, ErrOpenSSHConfigConflict
		}
		if _, exists := seen[host]; exists {
			return nil, ErrOpenSSHConfigConflict
		}
		seen[host] = struct{}{}
		users := matchUserPattern(target)
		fmt.Fprintf(&out, "Host %s\n    Port %d\nMatch host %s user \"%s\" %s%s\n", host, target.Port, host, users, certificateHelperSkip(target.Alias), certificateMatchCommand(owned.CertificateCommand, host))
		fmt.Fprintf(&out, "Match host %s user \"%s\"\n", host, users)
		out.WriteString("    IdentityAgent " + quoteOpenSSHPath(owned.Agent) + "\n")
		out.WriteString("    IdentityFile " + quoteOpenSSHPath(owned.Identity) + "\n")
		out.WriteString("    CertificateFile " + quoteOpenSSHPath(managedCertificatePathIn(filepath.Dir(owned.Identity), target.Alias)) + "\n")
		out.WriteString(ownedOpenSSHManagedAuth)
	}
	out.WriteString("Host *.*." + domain + "\n    ProxyCommand " + owned.ProxyCommand + "\n")
	if len(owned.LANPrefixes) > 0 {
		line, err := lanMatchLine(owned.CertificateCommand, owned.LANPrefixes)
		if err != nil {
			return nil, err
		}
		out.WriteString(line + "    ProxyCommand " + owned.ProxyCommand + "\n")
	}
	// Prior art: teleport/lib/config/openssh/openssh.go:59 (`Host *.<cluster> !<proxy>` excludes hosts by negation).
	out.WriteString("Host *." + domain + " !*.*." + domain + "\n")
	out.WriteString("    ProxyCommand " + owned.ProxyCommand + "\n")
	out.WriteString("    KnownHostsCommand " + owned.KnownHostsCommand + "\n")
	out.WriteString(ownedOpenSSHTransport)
	out.WriteString(openSSHEndMarker + "\n")
	return []byte(out.String()), nil
}

// parseOwnedOpenSSH reads a fragment in the current format and accepts it only when rendering what
// was read gives back exactly the same bytes, so no line outside the format can pass.
func parseOwnedOpenSSH(value []byte, domain string) (ownedOpenSSH, bool) {
	lines := strings.Split(strings.TrimSuffix(string(value), "\n"), "\n")
	var owned ownedOpenSSH
	index := 1
	for index+10 < len(lines) && strings.HasPrefix(lines[index], "Host ") && lines[index] != "Host *.*."+domain {
		host := strings.TrimPrefix(lines[index], "Host ")
		alias, err := ParseAliasHost(host, domain)
		port, portErr := strconv.ParseUint(strings.TrimPrefix(lines[index+1], "    Port "), 10, 16)
		prefix, execPrefix, execSuffix := "Match host "+host+" user \"", "\" "+certificateHelperSkip(alias)+"exec \"", " __ssh-certificate --host "+host+"\""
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
	if index+2 >= len(lines) || lines[index] != "Host *.*."+domain {
		return ownedOpenSSH{}, false
	}
	index += 2
	if strings.HasPrefix(lines[index], "Match host ") {
		command, prefixes, ok := parseLANMatchLine(lines[index])
		if !ok {
			return ownedOpenSSH{}, false
		}
		if len(owned.Targets) == 0 {
			owned.CertificateCommand = command
		}
		owned.LANPrefixes = prefixes
		index += 2
	}
	if index+3 >= len(lines) || lines[index] != "Host *."+domain+" !*.*."+domain || !strings.HasPrefix(lines[index+1], "    ProxyCommand ") || !strings.HasPrefix(lines[index+2], "    KnownHostsCommand ") {
		return ownedOpenSSH{}, false
	}
	owned.ProxyCommand = strings.TrimPrefix(lines[index+1], "    ProxyCommand ")
	owned.KnownHostsCommand = strings.TrimPrefix(lines[index+2], "    KnownHostsCommand ")
	rendered, err := formatOwnedOpenSSH(domain, owned)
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
