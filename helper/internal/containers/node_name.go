package containers

import (
	"os"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/selfhost"
)

// hostname is os.Hostname; a variable so a test can name the host.
var hostname = os.Hostname

// NodeName is the name the relay, edge, server and pbh itself report as their node (reporting.NodeNameEnv): a
// managed global node's server name label (selfhost.NodeName), or for a server installation the first label of the
// host's name. A self-hosted relay or edge has none: its operator's free-text name is never sent. reporting.NodeName
// drops anything that is not one DNS label.
func NodeName(dir string) string {
	if name := selfhost.NodeName(dir); name != "" {
		return name
	}
	if !ServerInstalled(dir) {
		return ""
	}
	return hostLabel()
}

// hostLabel is the name of a machine with a server. The server itself always has this one: a node that joins later must not make it
// look changed (serverRuntime.spec).
func hostLabel() string {
	host, err := hostname()
	if err != nil {
		return ""
	}
	label, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(host)), ".")
	return label
}
