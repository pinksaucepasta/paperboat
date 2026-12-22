// Package machineservices discovers local TCP and UDP services eligible for private
// machine-service announcement. Automatic discovery lists the loopback and
// wildcard listeners of every OS user from the socket tables, without probing
// ports or reporting process metadata. Explicit publications
// may check only their exact authorized loopback targets.
package machineservices

import (
	"context"
	"errors"
	"io"
	"sort"

	"github.com/pinksaucepasta/paperboat/shared/boundedread"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

const maximumSnapshotBytes = 4 << 20

var (
	ErrDiscoveryUnavailable = errors.New("machine service discovery unavailable")
	ErrSnapshotTooLarge     = errors.New("machine service socket table exceeds 4 MiB")
)

type Service struct {
	Port     uint16
	Loopback string
	// OtherUser marks a listener another OS user (or the system) owns. It is listed like any other; the
	// announcement only uses it to keep the daemon user's own ports when the list is truncated.
	OtherUser bool
	// UDP is a UDP port others may ask, not a TCP listener.
	UDP bool
}

// udpService says whether an unconnected UDP socket on port is a service: UDP has no listening state, so the ports
// programs ask others from are left out.
func udpService(port uint16) bool {
	return port != 0 && !wire.ClientUDPPort(int(port), ephemeralFrom())
}

func Snapshot(ctx context.Context) ([]Service, error) {
	if ctx == nil {
		return nil, ErrDiscoveryUnavailable
	}
	services, err := snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return normalize(services), nil
}

func normalize(in []Service) []Service {
	seen := make(map[Service]int, len(in))
	out := make([]Service, 0, len(in))
	for _, service := range in {
		if service.Port == 0 || service.Loopback != "127.0.0.1" && service.Loopback != "::1" {
			continue
		}
		key := Service{Port: service.Port, Loopback: service.Loopback, UDP: service.UDP}
		if index, ok := seen[key]; ok {
			// SO_REUSEPORT or a second table: the daemon user's own listener wins.
			out[index].OtherUser = out[index].OtherUser && service.OtherUser
			continue
		}
		seen[key] = len(out)
		out = append(out, service)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UDP != out[j].UDP {
			return out[j].UDP
		}
		if out[i].Port != out[j].Port {
			return out[i].Port < out[j].Port
		}
		return out[i].Loopback < out[j].Loopback
	})
	return out
}

func readBounded(r io.Reader, remaining int64) ([]byte, error) {
	data, err := boundedread.All(r, remaining)
	if errors.Is(err, boundedread.ErrTooLarge) {
		return nil, ErrSnapshotTooLarge
	}
	return data, err
}
