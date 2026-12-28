package managedssh

import (
	"errors"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// SSH to published LAN services: `ssh user@<service>.<machine>.<ending>` reaches a host service and
// `ssh user@192.168.1.50.<machine>.<ending>` a host of a published subnet, both through the machine that published them;
// the daemon's route table (lanroute) picks the route. The LAN host keeps its own host keys in the user's normal known_hosts: pb
// pins nothing and offers no managed certificate.

var (
	// ErrServiceHostInvalid is a host that is neither <service>.<machine>.<domain> nor <address>.<machine>.<domain>.
	ErrServiceHostInvalid = errors.New("SSH host is not <service>.<machine>.<domain>")
)

// ParseServiceHost accepts <service>.<machine>.<domain>, and <address>.<machine>.<domain> for a host of a published
// subnet (lanaddr.HostLabels; service is then the address's labels). Any other numeric first label is a port, never a
// service. <domain> is any of the endings.
func ParseServiceHost(host string, endings sshnames.Endings) (service, machine string, err error) {
	name, ok := endings.Cut(host)
	if !ok {
		return "", "", ErrServiceHostInvalid
	}
	if address, machine, ok := lanaddr.CutHostLabels(name); ok && validAliasLabel(machine) {
		return lanaddr.HostLabels(address), machine, nil
	}
	service, machine, ok = strings.Cut(name, ".")
	if !ok || !validAliasLabel(service) || !validAliasLabel(machine) || allDigits(service) {
		return "", "", ErrServiceHostInvalid
	}
	return service, machine, nil
}

// ServiceArgument is what the fragment adds to pb's commands for a LAN host named <service>.<ending>. Its name looks like a
// machine's, so the command says which one OpenSSH applied the rules of: with it pb never connects to a machine, whose
// host key the LAN host rules would not check, and without it never to a LAN host.
const ServiceArgument = " --service"

// ParseShortServiceHost accepts a LAN host's workspace name, <service>.<ending>.
func ParseShortServiceHost(host string, endings sshnames.Endings) (string, error) {
	name, err := ParseAliasHost(host, endings)
	if err != nil || allDigits(name) {
		return "", ErrServiceHostInvalid
	}
	return name, nil
}

func allDigits(value string) bool {
	return strings.Trim(value, "0123456789") == ""
}
