package runtime

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
)

// Private access across an update. The server binds every private grant to the boot id and generation of the machine's
// port announcement, so a worker that announced under a new boot id ended every private connection and exit node of the
// machine until each client had a new grant (2026-12-24: 7 s to over 40 s). The worker of the host that takes over from
// a running one therefore goes on with the announcement: same boot id, start time, generation, ports and port policy.
//
// The announcement holds no secret and is no authority: the server still answers for every grant. It lies in an
// owner-only file, and only a worker whose hostd just proved itself to the running generation on the handover socket
// (peer uid and handover token, hostdproto.DialHandover) reads it. Every other start is a new boot.

// TakeoverEnv is set by a hostd that holds the running generation's handover connection, for the worker it starts.
const TakeoverEnv = "PAPERBOAT_HOSTD_TAKEOVER"

const (
	machineServicesHandoverFile   = "machine-services-handover.json"
	machineServicesHandoverSchema = "paperboat.machine-services-handover/v1"
	machineServicesHandoverLimit  = 64 << 10
)

type machineServicesHandover struct {
	Schema                 string                    `json:"schema"`
	MachineID              string                    `json:"machine_id"`
	InstallationGeneration uint64                    `json:"installation_generation"`
	OSBootID               string                    `json:"os_boot_id"`
	BootID                 string                    `json:"boot_id"`
	StartedAt              time.Time                 `json:"started_at"` // on the server's clock, as announced
	Generation             uint64                    `json:"generation"`
	Ports                  []api.MachineServicePort  `json:"ports"`
	UDPPorts               []api.MachineServicePort  `json:"udp_ports"`
	Policy                 api.MachineServicesPolicy `json:"policy"`
}

// takeOverMachineServices continues the running generation's announcement when takeover says there is one; any other
// start forgets the last one.
func (s *runtimeObservationSender) takeOverMachineServices(path string, takeover bool) {
	s.machineServicesHandoverPath = path
	if takeover {
		handed, err := readMachineServicesHandover(path)
		if err == nil && handed.MachineID == s.machineID && handed.InstallationGeneration == s.installationGeneration && handed.OSBootID == s.osBootID {
			s.machineServicesHanded = handed
			s.machineServicesGeneration, s.machineServicesPolicy = handed.Generation, handed.Policy
			s.machineServicesPorts, s.machineServicesUDPPorts = handed.Ports, handed.UDPPorts
			return
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("private connections of the last version end: its port announcement could not be read", "error", err)
		}
	}
	_ = os.Remove(path)
}

func readMachineServicesHandover(path string) (machineServicesHandover, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return machineServicesHandover{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > machineServicesHandoverLimit {
		return machineServicesHandover{}, errors.New("not a regular file of the expected size")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return machineServicesHandover{}, err
	}
	var handed machineServicesHandover
	if err := json.Unmarshal(data, &handed); err != nil {
		return machineServicesHandover{}, err
	}
	if handed.Schema != machineServicesHandoverSchema || handed.BootID == "" || handed.StartedAt.IsZero() || handed.Generation == 0 {
		return machineServicesHandover{}, errors.New("not a port announcement")
	}
	return handed, nil
}

// recordMachineServicesHandover keeps the announcement the server just took for the next worker.
func (s *runtimeObservationSender) recordMachineServicesHandover() {
	if s.machineServicesHandoverPath == "" {
		return
	}
	started := s.machineServicesStartedAt()
	s.machineServicesMu.Lock()
	defer s.machineServicesMu.Unlock()
	data, err := json.Marshal(machineServicesHandover{Schema: machineServicesHandoverSchema, MachineID: s.machineID, InstallationGeneration: s.installationGeneration,
		OSBootID: s.osBootID, BootID: s.machineServicesBootID(), StartedAt: started, Generation: s.machineServicesGeneration,
		Ports: s.machineServicesPorts, UDPPorts: s.machineServicesUDPPorts, Policy: s.machineServicesPolicy})
	if err == nil && slices.Equal(data, s.machineServicesRecorded) {
		return
	}
	if err == nil {
		err = atomicfile.Write(s.machineServicesHandoverPath, data, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1, Volatile: true})
	}
	if err != nil {
		// An older record would continue an announcement the server no longer has.
		_ = os.Remove(s.machineServicesHandoverPath)
		s.machineServicesRecorded = nil
		slog.Warn("private connections will end at the next update: the port announcement could not be kept", "error", err)
		return
	}
	s.machineServicesRecorded = data
}

// machineServicesBootID names the announcement private grants are bound to: this process's start, or the one it continues.
func (s *runtimeObservationSender) machineServicesBootID() string {
	if s.machineServicesHanded.BootID != "" {
		return s.machineServicesHanded.BootID
	}
	return s.lazyBootID
}

func (s *runtimeObservationSender) machineServicesStartedAt() time.Time {
	if !s.machineServicesHanded.StartedAt.IsZero() {
		return s.machineServicesHanded.StartedAt
	}
	return s.startedOnServerClock()
}

// machineServicesConflict follows a refused stale announcement: another worker of this machine announced meanwhile, during
// a handover. The policy and ports stay, so no open connection ends on it, and the next announcement is a newer one.
func (s *runtimeObservationSender) machineServicesConflict() {
	s.machineServicesMu.Lock()
	defer s.machineServicesMu.Unlock()
	s.machineServicesGeneration++
}

// Retire ends this worker's observations once the next worker took over: that one speaks for the machine now. The private
// connections this one still serves are then judged by the server alone, which knows the successor's announcement.
func (s *runtimeObservationService) Retire() {
	s.sender.retired.Store(true)
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.cancel, s.done = nil, nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func machineServicesHandoverPath(stateRoot string) string {
	return filepath.Join(stateRoot, "runtime", machineServicesHandoverFile)
}
