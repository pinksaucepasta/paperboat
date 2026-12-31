package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"

	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

const machineCapabilitiesSchemaV1 = "paperboat.machine-capabilities/v1"

// machineCapabilitySelection is which services the machine's home policy leaves on for everyone (a src ["*"] deny
// turns one off); the server sends it with every runtime observation answer.
type machineCapabilitySelection struct {
	Terminal      bool `json:"terminal"`
	Exec          bool `json:"exec"`
	ManagedSSH    bool `json:"managed_ssh"`
	Files         bool `json:"files"`
	TunnelManage  bool `json:"tunnel_manage"`
	PrivateAccess bool `json:"private_access"`
}

type machineCapabilityPolicy struct {
	Schema  string                     `json:"schema"`
	Desired machineCapabilitySelection `json:"desired"`
}

// machineCapabilityReconciler gets the policy that was in force before and the one that is now; they are the same when a
// failed cleanup is tried again.
type machineCapabilityReconciler func(context.Context, machineCapabilitySelection, machineCapabilitySelection) error

// machineCapabilityController closes admission as soon as a changed policy
// arrives, then closes what runs of a service turned off.
type machineCapabilityController struct {
	// applying runs one Apply at a time, so a slower cleanup never lands after a newer answer's.
	applying  sync.Mutex
	mu        sync.RWMutex
	desired   machineCapabilitySelection
	applied   machineCapabilitySelection
	reconcile machineCapabilityReconciler
	// statePath keeps the last applied policy across restarts, so admission gates hold while Paperboat
	// is unreachable (F5-08, F21-11); generation fences it to this installation.
	statePath  string
	generation uint64
	// policyPath is statePath, kept after the next worker took over; saveFailed: that file lacks this worker's last policy.
	policyPath string
	saveFailed bool
}

type persistedMachineCapabilities struct {
	InstallationGeneration uint64                     `json:"installation_generation"`
	Desired                machineCapabilitySelection `json:"desired"`
}

// Persist loads the last applied policy saved for this installation generation into the admission gate
// and saves each applied policy from then on. A file from another generation, or one that does not
// parse, is ignored. The loaded policy only opens gates; the first server answer is always applied
// and wins at once, including one that turns a capability off.
func (c *machineCapabilityController) Persist(path string, generation uint64) {
	if c == nil || path == "" || generation == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.statePath, c.policyPath, c.generation = path, path, generation
	if saved, ok := savedMachineCapabilities(path, generation); ok {
		c.desired = saved
	}
}

func savedMachineCapabilities(path string, generation uint64) (machineCapabilitySelection, bool) {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) > 4<<10 {
		return machineCapabilitySelection{}, false
	}
	var saved persistedMachineCapabilities
	if json.Unmarshal(raw, &saved) != nil || saved.InstallationGeneration != generation {
		return machineCapabilitySelection{}, false
	}
	return saved.Desired, true
}

// follow applies what the next worker saves, until ctx ends: a retired worker hears nothing from the server itself, and a
// service turned off must close what it still runs of it. It saves nothing: the file is the next worker's now.
func (c *machineCapabilityController) follow(ctx context.Context, every time.Duration) {
	if c == nil {
		return
	}
	c.mu.Lock()
	path, generation := c.statePath, c.generation
	c.statePath = ""
	c.mu.Unlock()
	if path == "" {
		return
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		if saved, ok := savedMachineCapabilities(path, generation); ok {
			if err := c.Apply(ctx, machineCapabilityPolicy{Schema: machineCapabilitiesSchemaV1, Desired: saved}); err != nil && ctx.Err() == nil {
				slog.Warn("what runs of a service that was turned off is not closed yet; trying again", "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// managedSSHOn is whether the machine's newest policy has SSH on. The workers of a machine share one key file, so a worker
// that lags behind asks this, not its own gate, before it changes the file.
func (c *machineCapabilityController) managedSSHOn() bool {
	c.mu.RLock()
	path, generation, on, own := c.policyPath, c.generation, c.desired.ManagedSSH, c.saveFailed
	c.mu.RUnlock()
	if path != "" && !own {
		if saved, ok := savedMachineCapabilities(path, generation); ok {
			return saved.ManagedSSH
		}
	}
	return on
}

func (c *machineCapabilityController) saveLocked() error {
	if c.statePath == "" {
		return nil
	}
	raw, err := json.Marshal(persistedMachineCapabilities{InstallationGeneration: c.generation, Desired: c.desired})
	if err != nil {
		return err
	}
	return atomicfile.Write(c.statePath, raw, atomicfile.CurrentOwnerOptions(0o600))
}

func (c *machineCapabilityController) SetReconciler(reconcile machineCapabilityReconciler) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.reconcile = reconcile
	c.mu.Unlock()
}

// reconcileMachineCapabilities closes whatever runs of a service that is off, whatever the previous policy was: work
// started under a policy loaded from disk while Paperboat was unreachable is closed too.
func (h *Host) reconcileMachineCapabilities(ctx context.Context, previous, next machineCapabilitySelection) error {
	if h == nil {
		return nil
	}
	var result error
	if h.hostd != nil && h.hostd.Workloads().ManagedSSH != nil {
		// First, for closing the rest can take long. The policy is why these sessions end, never an update.
		ssh := h.hostd.Workloads().ManagedSSH
		service, refreshes := h.managedSSHSelection.(interface{ Refresh() })
		if next.ManagedSSH && !previous.ManagedSSH && refreshes {
			result = ssh.TurnOn()
			service.Refresh()
		} else if next.ManagedSSH {
			result = ssh.Enable()
		} else {
			// It cuts them at once and then waits for them; one that hangs must not hold back the rest. The next try waits again.
			cutCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			result = ssh.Disable(cutCtx)
			cancel()
		}
	}
	if !next.Terminal {
		for _, snapshot := range h.sessions.List() {
			_, err := h.sessions.Close(ctx, snapshot.ID)
			result = errors.Join(result, err)
		}
	}
	if !next.Exec {
		for _, snapshot := range h.executions.ActiveSnapshots() {
			execution, err := h.executions.Get(snapshot.OperationID)
			if err == nil {
				err = execution.Cancel(ctx)
			}
			result = errors.Join(result, err)
		}
	}
	if !next.ManagedSSH && h.dispatcher != nil {
		result = errors.Join(result, h.dispatcher.CloseSSHStreams())
		if h.managedSSHSelection != nil {
			result = errors.Join(result, h.managedSSHSelection.Disable(ctx))
		}
	}
	if !next.Files && h.transfers != nil {
		result = errors.Join(result, h.transfers.CancelActive(ctx))
	}
	return result
}

func newMachineCapabilityController(reconcile machineCapabilityReconciler) *machineCapabilityController {
	return &machineCapabilityController{reconcile: reconcile}
}

func (c *machineCapabilityController) Enabled(capability string) bool {
	if c == nil {
		return false
	}
	c.mu.RLock()
	desired := c.desired
	c.mu.RUnlock()
	switch capability {
	case "terminal.v1", "config.plan.v1": // setting up config sync from the console takes the terminal right
		return desired.Terminal
	case terminaldetails.Capability: // terminals' details or file lists; the answer asks for the one
		return desired.Terminal || desired.Files
	case "exec.v1":
		return desired.Exec
	case "ssh.v1":
		return desired.ManagedSSH
	case "file-transfer.v1", "inbox.list.v1", "inbox.read.v1", "inbox.delete.v1", "inbox.send.v1", "inbox.size.v1", "inbox.hold.v1":
		return desired.Files
	case "tunnel.create.v1":
		return desired.TunnelManage
	case "private.access.v1":
		return desired.PrivateAccess
	case "config.compare.v1", "inspector.v1", "recording.v1", machinechannel.Capability:
		return true // not services the policy turns off: config sync, the tunnel inspector, session recording, the console's machine channel (its Inbox requests ask for theirs)
	default:
		return false // a capability nobody named here is never admitted by accident
	}
}

// Apply makes policy the admission gate at once, then closes what runs of a service it turned off. A failed
// cleanup is retried with the next answer, which applies the same policy again.
func (c *machineCapabilityController) Apply(ctx context.Context, policy machineCapabilityPolicy) error {
	if c == nil || policy.Schema != machineCapabilitiesSchemaV1 {
		return errors.New("machine capability policy is invalid")
	}
	c.applying.Lock()
	defer c.applying.Unlock()
	c.mu.Lock()
	if policy.Desired == c.desired && policy.Desired == c.applied {
		c.mu.Unlock()
		return nil
	}
	previous := c.desired
	c.desired = policy.Desired
	// Before the cleanup, which can take long or fail: a retired worker closes its part from this file (follow).
	err := c.saveLocked()
	if c.saveFailed = err != nil; err != nil {
		slog.Warn("machine capabilities could not be saved for a restart while Paperboat is unreachable", "error", err)
	}
	c.mu.Unlock()
	if c.reconcile != nil {
		if err := c.reconcile(ctx, previous, policy.Desired); err != nil {
			return err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.applied = policy.Desired
	return nil
}

func applyRuntimeMachineCapabilities(ctx context.Context, body []byte, controller *machineCapabilityController) error {
	var response struct {
		Data struct {
			Policy *machineCapabilityPolicy `json:"machine_capabilities"`
		} `json:"data"`
	}
	if controller == nil || json.Unmarshal(body, &response) != nil || response.Data.Policy == nil {
		return errors.New("runtime response has no machine capability policy")
	}
	return controller.Apply(ctx, *response.Data.Policy)
}
