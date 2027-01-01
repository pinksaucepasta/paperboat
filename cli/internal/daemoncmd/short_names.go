package daemoncmd

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// shortNames are the short names each machine was last listed with, kept in a file: the server lists online machines only,
// so after a restart nothing else knows those of an offline one.
type shortNames struct {
	path         string
	hosts, ports lanroute.Listed
	saved        []byte
}

type savedShortNames struct {
	Workspace string   `json:"workspace"`
	MachineID string   `json:"machine_id"`
	Hosts     []string `json:"hosts,omitempty"`
	Ports     []string `json:"ports,omitempty"`
}

const maximumShortNamesBytes = 4 << 20

// loadShortNames starts empty without a readable file: the names come back with the next listing.
func loadShortNames(stateRoot string) *shortNames {
	n := &shortNames{path: filepath.Join(stateRoot, "short-names.json"), hosts: lanroute.Listed{}, ports: lanroute.Listed{}}
	file, err := os.Open(n.path)
	if err != nil {
		return n
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maximumShortNamesBytes))
	var machines []savedShortNames
	if err != nil || json.Unmarshal(data, &machines) != nil {
		return n
	}
	for _, m := range machines {
		key := [2]string{m.Workspace, m.MachineID}
		n.hosts[key], n.ports[key] = m.Hosts, m.Ports
	}
	n.saved = data
	return n
}

// save writes the names of machines when they changed; a machine that is gone is left out.
func (n *shortNames) save(machines []api.UserMachine) {
	if len(machines) == 0 { // signed out, or nothing read yet
		return
	}
	kept := []savedShortNames{}
	for key, hosts := range n.hosts { // both have the same machines
		ports := n.ports[key]
		if len(hosts)+len(ports) > 0 && slices.ContainsFunc(machines, func(m api.UserMachine) bool { return m.ID == key[1] }) {
			kept = append(kept, savedShortNames{Workspace: key[0], MachineID: key[1], Hosts: hosts, Ports: ports})
		}
	}
	slices.SortFunc(kept, func(a, b savedShortNames) int {
		return cmp.Or(cmp.Compare(a.Workspace, b.Workspace), cmp.Compare(a.MachineID, b.MachineID))
	})
	data, err := json.Marshal(kept)
	if err != nil || bytes.Equal(data, n.saved) || len(kept) == 0 && n.saved == nil {
		return
	}
	options := atomicfile.CurrentOwnerOptions(0o600)
	options.Volatile = true
	if err := atomicfile.Write(n.path, data, options); err != nil {
		diagnosticlog.TryWarn("the short names of services were not saved", "error", err)
		return
	}
	n.saved = data
}
