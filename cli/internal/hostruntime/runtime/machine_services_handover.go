package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/shared/safego"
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
	// machineServicesLead is how far a worker that takes over raises the generation: both workers announce until the old
	// one retires, and whatever the old one still counts up stays below, so the server refuses it.
	machineServicesLead = 1 << 20
	// machineServicesSuccessorWait is how long a refused worker leaves the announcement to its successor: as long as a
	// handover may take. A worker not retired by then has none (the takeover failed) and speaks for the machine again.
	machineServicesSuccessorWait = hostdproto.HandoverCommitTimeout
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
			s.machineServicesGeneration, s.machineServicesPolicy = handed.Generation+machineServicesLead, handed.Policy
			s.machineServicesPorts, s.machineServicesUDPPorts = handed.Ports, handed.UDPPorts
			return
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("private connections of the last version end: its port announcement could not be read", "error", err)
		}
		return // the running generation's file: it serves on when this takeover fails
	}
	_ = os.Remove(path)
}

func readMachineServicesHandover(path string) (machineServicesHandover, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return machineServicesHandover{}, err
	}
	if !info.Mode().IsRegular() { // before the open, which waits on a pipe
		return machineServicesHandover{}, errors.New("not a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return machineServicesHandover{}, err
	}
	defer file.Close()
	if opened, err := file.Stat(); err != nil || !os.SameFile(info, opened) {
		return machineServicesHandover{}, errors.Join(errors.New("replaced while it was opened"), err)
	}
	data, err := io.ReadAll(io.LimitReader(file, machineServicesHandoverLimit))
	if err != nil {
		return machineServicesHandover{}, err
	}
	var handed machineServicesHandover
	if err := json.Unmarshal(data, &handed); err != nil {
		return machineServicesHandover{}, err
	}
	if handed.Schema != machineServicesHandoverSchema || handed.MachineID == "" || handed.InstallationGeneration == 0 || handed.OSBootID == "" ||
		handed.BootID == "" || handed.StartedAt.IsZero() || handed.Generation == 0 || !validMachineServicesPolicy(handed.Policy) {
		return machineServicesHandover{}, errors.New("not a port announcement")
	}
	return handed, nil
}

// recordMachineServicesHandover keeps the announcement the server just took for the next worker; nil is one it refused.
func (s *runtimeObservationSender) recordMachineServicesHandover(accepted *api.MachineServicesSnapshot) {
	if s.machineServicesHandoverPath == "" || s.retired.Load() { // the file is the next worker's now
		return
	}
	s.machineServicesMu.Lock()
	defer s.machineServicesMu.Unlock()
	s.machineServicesConflictAt = time.Time{}
	if accepted == nil {
		_ = os.Remove(s.machineServicesHandoverPath)
		s.machineServicesRecorded = nil
		return
	}
	data, err := json.Marshal(machineServicesHandover{Schema: machineServicesHandoverSchema, MachineID: s.machineID, InstallationGeneration: accepted.InstallationGeneration,
		OSBootID: s.osBootID, BootID: accepted.BootID, StartedAt: accepted.StartedAt, Generation: accepted.Generation,
		Ports: accepted.Services, UDPPorts: accepted.UDPServices, Policy: s.machineServicesPolicy})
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

// machineServicesConflictCode is the server's refusal of an announcement older than the one it has.
const machineServicesConflictCode = "machine_services_conflict"

// machineServicesConflict follows that refusal: the worker that takes over announced meanwhile. The policy and ports stay,
// so no open connection ends on it, and the successor is not overwritten (machineServicesSuccessorWait).
func (s *runtimeObservationSender) machineServicesConflict(now time.Time) {
	s.machineServicesMu.Lock()
	defer s.machineServicesMu.Unlock()
	if s.machineServicesConflictAt.IsZero() {
		s.machineServicesConflictAt = now
	} else if now.Sub(s.machineServicesConflictAt) >= machineServicesSuccessorWait {
		s.machineServicesGeneration += 2 * machineServicesLead // above the failed successor's
	}
}

// leavesMachineServices reports whether the worker that takes over announces the ports. This one's observations go on
// without them: refused as a whole, they would show the machine offline while a slow successor starts.
func (s *runtimeObservationSender) leavesMachineServices(now time.Time) bool {
	s.machineServicesMu.Lock()
	defer s.machineServicesMu.Unlock()
	return !s.machineServicesConflictAt.IsZero() && now.Sub(s.machineServicesConflictAt) < machineServicesSuccessorWait
}

// Retire ends this worker's observations once the next worker took over: that one speaks for the machine now, and the
// services it is told to turn off are followed from its file. The private
// connections this one still serves are then judged by the server alone, which knows the successor's announcement.
func (s *runtimeObservationService) Retire(ctx context.Context) {
	if s.sender.retired.Swap(true) {
		return
	}
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.cancel, s.done = nil, nil
	s.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-ctx.Done():
	}
	followCtx, cancel := context.WithCancel(context.Background())
	done = make(chan struct{})
	s.mu.Lock()
	s.cancel, s.done = cancel, done // Shutdown ends it
	s.mu.Unlock()
	go func() {
		defer safego.Report()
		defer close(done)
		s.sender.capabilitiesController.follow(followCtx, retiredPolicyPoll)
	}()
}

// retiredPolicyPoll is how soon a retired worker closes what runs of a service that was turned off.
const retiredPolicyPoll = time.Second

func machineServicesHandoverPath(stateRoot string) string {
	return filepath.Join(stateRoot, "runtime", machineServicesHandoverFile)
}
