package localdaemon

import (
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// Reads is what one inventory pass asks the server for. A change topic asks for what it can have changed (the server's
// publish_* triggers) and the rest is reused: until 2026-12-23 every topic read everything, 7 to 10 requests each.
type Reads uint16

const (
	// ReadMachines is the account's machines and each known team's.
	ReadMachines Reads = 1 << iota
	// ReadWorkspaces is which teams there are.
	ReadWorkspaces
	// ReadServices is every machine's ports and published services.
	ReadServices
	readCompletions
	readInbox
	// applyLocal applies what is held again, without a request.
	applyLocal
	// onlyIfChanged stops after the machine list when it is the held one (healthyProjectionFreshness).
	onlyIfChanged

	// ReadAll is a start, a changed network, a failure before, or someone who asked for it.
	ReadAll = ReadMachines | ReadWorkspaces | ReadServices | readCompletions | readInbox
	// An access change can add or end a membership, a share or a rule on a machine or its services.
	readAccess = ReadMachines | ReadWorkspaces | ReadServices
	// The safety net: a machine that went offline moves no topic, and a Team Inbox topic can be missed.
	readFallback = ReadMachines | readInbox | onlyIfChanged
)

var errNothingToPublish = errors.New("the pass changed no machine")

func signal(wake chan struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}

// heldMachines is the last answered list with this computer's managed SSH state as it is now.
func (i *Inventory) heldMachines() []api.UserMachine {
	machines := append([]api.UserMachine(nil), i.projectionMachines...)
	if source, ok := i.source.(interface{ StampLocal([]api.UserMachine) }); ok {
		source.StampLocal(machines)
	}
	return machines
}

func (i *Inventory) completionAge() time.Duration {
	i.completionMu.RLock()
	defer i.completionMu.RUnlock()
	if i.completionAt.IsZero() {
		return healthyProjectionFreshness
	}
	return i.clock().Sub(i.completionAt)
}

// renameCompletions follows a machine list without reading previews and terminals: the names are the list's, and a
// preview or terminal of a machine that left it goes with it.
func (i *Inventory) renameCompletions(machines []api.UserMachine) {
	if _, ok := i.source.(CompletionInventorySource); !ok {
		return
	}
	items := machineCompletionItems(machines)
	listed := make(map[string]bool, len(machines))
	for _, machine := range machines {
		listed[machine.EnvironmentID] = true
	}
	i.completionMu.Lock()
	defer i.completionMu.Unlock()
	if i.completion.Validate() != nil {
		return
	}
	for _, item := range i.completion.Items {
		if (item.Kind == "preview" || item.Kind == "session") && (item.EnvironmentID == "" || listed[item.EnvironmentID]) {
			items = append(items, item)
		}
	}
	next := localapi.CompletionSnapshot{Schema: i.completion.Schema, ObservedAt: i.completion.ObservedAt, Items: boundedCompletionItems(items)}
	if next.Validate() == nil {
		i.completion = next
	}
}
