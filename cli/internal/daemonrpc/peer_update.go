//lint:file-ignore ST1003 PeerUpdate keeps the field and getter names of the generated daemon.proto peer messages the coordinator maps it from and to

package daemonrpc

import "slices"

// PeerUpdate is one machine of the signed-in account as the daemon's local access sees it: its name, its
// local address and the ports it exports. It replaced the generated message of the deleted gRPC control sync
// (F21-07); the getters are nil-safe like the generated ones.
type PeerUpdate struct {
	PeerId        string
	Alias         string
	AssignedIp    string
	Online        bool
	Approved      bool
	ExportedPorts []int32
	// UDPPorts are the UDP ports it exports; the ones above are TCP.
	UDPPorts []int32
	// Services are the machine's published LAN hosts this computer serves locally: host services, then subnets' hosts.
	Services []ServiceUpdate
}

// ServiceUpdate is one published LAN host: its name label (lanaddr.HostLabels for a subnet's host), the server's
// preferred local address and its canonical known port set ("22,80,8000-8100,53/udp"; empty: no ports yet).
type ServiceUpdate struct {
	ID, Name, Address, Ports string
	SubnetHost               bool
	// Names are the ones that lead to it here, without the domain (lanroute.Names); a subnet's host has its label under its machine.
	Names []string
	// Port is the one port of an app on another device: it has names for browsers, no address and no listeners.
	Port int
}

func (p *PeerUpdate) GetServices() []ServiceUpdate {
	if p == nil {
		return nil
	}
	return p.Services
}

func (p *PeerUpdate) GetPeerId() string {
	if p == nil {
		return ""
	}
	return p.PeerId
}

func (p *PeerUpdate) GetAlias() string {
	if p == nil {
		return ""
	}
	return p.Alias
}

func (p *PeerUpdate) GetAssignedIp() string {
	if p == nil {
		return ""
	}
	return p.AssignedIp
}

func (p *PeerUpdate) GetOnline() bool { return p != nil && p.Online }

func (p *PeerUpdate) GetApproved() bool { return p != nil && p.Approved }

func (p *PeerUpdate) GetExportedPorts() []int32 {
	if p == nil {
		return nil
	}
	return p.ExportedPorts
}

func (p *PeerUpdate) GetUDPPorts() []int32 {
	if p == nil {
		return nil
	}
	return p.UDPPorts
}

// Clone is an independent copy.
func (p *PeerUpdate) Clone() *PeerUpdate {
	if p == nil {
		return nil
	}
	copied := *p
	copied.ExportedPorts = slices.Clone(p.ExportedPorts)
	copied.UDPPorts = slices.Clone(p.UDPPorts)
	copied.Services = slices.Clone(p.Services)
	return &copied
}
