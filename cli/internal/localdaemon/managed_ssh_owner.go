package localdaemon

import (
	"context"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// managedSSHInstallTimeout bounds the first managed SSH configuration install, which asks the server.
const managedSSHInstallTimeout = 15 * time.Second

// managedSSHOwner starts managed SSH from the inventory refresh instead of before the daemon serves its
// local API. Its start talks to the server (key registration, client configuration, alias targets);
// run first, it kept the local API socket absent for 40 s and more on a slow server, so update
// validation and pairing saw no daemon and rolled back (test-up, test-e, 2026-10-23). A start that
// fails is retried on the next refresh instead of leaving managed SSH off until a restart. The outcome
// is reported when it changes. The runtime is started on lifetime, the daemon's context: its agent
// serves on that context, and starting it on a refresh's bounded context stopped the agent as soon as
// that refresh ended (round 7, the test host: no agent socket, `pb ssh` denied).
type managedSSHOwner struct {
	lifetime  context.Context
	config    ManagedSSHConfig
	start     func(context.Context, ManagedSSHConfig, []api.UserMachine) (*ManagedSSHRuntime, error)
	report    func(context.Context, error)
	onStarted func()

	mu       sync.Mutex
	runtime  *ManagedSSHRuntime
	reported bool
	lastCode string
	retry    *time.Timer
	failures int
}

// managedSSHRetryFirst and managedSSHRetryMost space the inventory refreshes asked for after a failed start or rewrite,
// doubling: the inventory itself asks again only on an event or after its 5 min fallback.
var managedSSHRetryFirst, managedSSHRetryMost = 30 * time.Second, 5 * time.Minute

// settle asks for another inventory refresh after a failure, and drops a pending one after a success.
func (o *managedSSHOwner) settle(err error) {
	if o.retry != nil {
		o.retry.Stop()
		o.retry = nil
	}
	if err == nil || o.onStarted == nil {
		o.failures = 0
		return
	}
	o.retry = time.AfterFunc(min(managedSSHRetryFirst<<min(o.failures, 4), managedSSHRetryMost), o.onStarted)
	o.failures++
}

// names are the running managed SSH's endings, the zero value before it starts.
func (o *managedSSHOwner) names() sshnames.Endings {
	if o == nil {
		return sshnames.Endings{}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.runtime.Names()
}

// refresh starts managed SSH when it is not running, else rewrites its aliases for machines (the
// inventory's latest list). A failed start is reported through report, not returned.
func (o *managedSSHOwner) refresh(ctx context.Context, machines []api.UserMachine) error {
	if o == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.runtime != nil {
		err := o.runtime.Refresh(ctx, machines)
		o.settle(err)
		return err
	}
	runtime, err := o.start(o.lifetime, o.config, machines)
	o.settle(err)
	code := ""
	if err != nil {
		code = ManagedSSHHealthCode(err)
	}
	if !o.reported || code != o.lastCode {
		o.report(ctx, err)
		o.reported, o.lastCode = true, code
	}
	if err != nil {
		return nil
	}
	o.runtime = runtime
	if o.onStarted != nil {
		o.onStarted()
	}
	return nil
}

func (o *managedSSHOwner) close() error {
	if o == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.settle(nil)
	if o.runtime == nil {
		return nil
	}
	err := o.runtime.Close()
	o.runtime = nil
	return err
}

// publishSSHNames puts the managed SSH endings in the local snapshot, so the CLI's SSH helpers ask no server.
func publishSSHNames(store *localapi.SnapshotStore, names sshnames.Endings) {
	if names.Canonical() == "" {
		return
	}
	_, _ = store.Update(time.Now(), func(current *localapi.Snapshot) (localapi.Snapshot, error) {
		if current == nil {
			return localapi.Snapshot{}, localapi.ErrSnapshotUnavailable
		}
		next := *current
		next.SSHDomain, next.SSHEndings = names.Canonical(), names.All()
		next.OwnDomain, next.OwnNames = names.Own()
		return next, nil
	})
}
