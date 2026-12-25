package sessionowner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workloadbridge"
)

// Connections owns only private client connections, never shells or stores.
// start starts this version's sessions process; another generation is never started again (its build may be gone).
type Connections struct {
	mu          sync.Mutex
	catalogMu   sync.Mutex
	catalog     Catalog
	active      Descriptor
	clients     map[string]*workloadbridge.Client
	descriptors map[string]Descriptor
	published   map[string]os.FileInfo   // descriptor file each connection was authenticated against
	resolving   map[string]chan struct{} // one connect or start at a time per generation
	start       func(context.Context, string) error
	router      *Router
	execs       map[string]string // operation ID -> generation
	// generations replaces the catalogue read in tests, whose root must be root-owned and so cannot be built unprivileged.
	generations func(context.Context) []string
}

func NewConnections(ctx context.Context, catalog Catalog, active Descriptor, start func(context.Context, string) error, maxSessions int) (*Connections, error) {
	if start == nil || active.Validate() != nil {
		return nil, ErrInvalid
	}
	all, err := catalog.ReadAll(ctx, active.Instance)
	if err != nil {
		return nil, err
	}
	owners := make(map[string]Owner, len(all))
	for _, d := range all {
		if !sameAccount(d, active) {
			return nil, ErrInvalid
		}
		owners[d.Generation] = Owner{Descriptor: d}
	}
	connections := &Connections{catalog: catalog, active: active, start: start, clients: make(map[string]*workloadbridge.Client), descriptors: make(map[string]Descriptor), published: make(map[string]os.FileInfo), resolving: make(map[string]chan struct{})}
	router, err := NewRouter(active.Generation, owners, maxSessions, connections.ensure)
	if err != nil {
		return nil, err
	}
	connections.router = router
	router.archive, router.deleteArchived = connections.archiveMetadata, connections.deleteArchived
	// paperboatd starts this version's sessions process; the host child starts it itself when it is missing.
	client, err := connectActiveOwner(ctx, active, start)
	if err != nil {
		return nil, err
	}
	connections.clients[active.Generation] = client
	connections.descriptors[active.Generation] = active
	return connections, nil
}

func (c *Connections) archiveMetadata(ctx context.Context, generation string, held bool) (workloadbridge.ArchiveMetadata, error) {
	// This authenticated reader runs in the current unprivileged owner. No
	// archived native process needs to start for global admission or listing.
	client := c.activeClient()
	if client == nil {
		return workloadbridge.ArchiveMetadata{}, session.ErrOwnerUnavailable
	}
	return client.ReadArchiveMetadata(ctx, generation, held)
}

func (c *Connections) deleteArchived(ctx context.Context, id string) (workloadbridge.ArchiveDeletion, error) {
	client := c.activeClient()
	if client == nil {
		return workloadbridge.ArchiveDeletion{}, session.ErrOwnerUnavailable
	}
	return client.DeleteArchived(ctx, id)
}

func (c *Connections) activeClient() *workloadbridge.Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.clients[c.active.Generation]
}

func sameAccount(a, b Descriptor) bool {
	return a.Instance == b.Instance && a.RuntimeRoot == b.RuntimeRoot && a.UID == b.UID && a.GID == b.GID && a.OwnerSID == b.OwnerSID
}
func (c *Connections) Service() (*session.RemoteManager, error) {
	if c == nil || c.router == nil {
		return nil, ErrInvalid
	}
	return session.NewRemoteManager(func(ctx context.Context, op string, body json.RawMessage) (json.RawMessage, error) {
		if refreshCatalogOperation(op) {
			if err := c.refreshCatalog(ctx); err != nil {
				return nil, err
			}
		}
		return c.router.Call(ctx, op, body)
	})
}

// refreshCatalog applies protected descriptor changes before operations whose
// routing or admission depends on the complete owner set. Fast per-session
// input and output calls keep using the cached ID index.
func (c *Connections) refreshCatalog(ctx context.Context) error {
	if c == nil || c.router == nil || ctx == nil {
		return ErrInvalid
	}
	c.catalogMu.Lock()
	defer c.catalogMu.Unlock()
	all, err := c.catalog.ReadAll(ctx, c.active.Instance)
	if err != nil {
		return err
	}
	owners := make(map[string]Owner, len(all))
	for _, descriptor := range all {
		if descriptor.Validate() != nil || !sameAccount(descriptor, c.active) {
			return ErrInvalid
		}
		owners[descriptor.Generation] = Owner{Descriptor: descriptor}
	}
	if _, exists := owners[c.active.Generation]; !exists {
		return session.ErrOwnerUnavailable
	}

	active, previous, _ := c.router.catalogSnapshot()
	if active == c.active.Generation && sameOwnerCatalog(previous, owners) {
		return nil
	}
	return c.router.SetOwners(c.active.Generation, owners)
}

func sameOwnerCatalog(a, b map[string]Owner) bool {
	if len(a) != len(b) {
		return false
	}
	for generation, owner := range a {
		other, exists := b[generation]
		if !exists || owner.Descriptor != other.Descriptor {
			return false
		}
	}
	return true
}

func refreshCatalogOperation(op string) bool {
	switch op {
	case "List", "ResourceCounts", "Snapshot", "SnapshotAtGeneration", "Create", "Delete", "DeleteAtGeneration", "Restart", "RestartAtGeneration", "RestartContext", "RestartAtGenerationContext", "Attach", "AttachParticipant", "AttachParticipantAtGeneration", "AttachLive", "AttachLiveParticipant", "AttachLiveParticipantAtGeneration":
		return true
	default:
		return false
	}
}
func (c *Connections) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, client := range c.clients {
		client.Close()
		delete(c.clients, key)
		delete(c.descriptors, key)
		delete(c.published, key)
	}
}

func (c *Connections) ensure(ctx context.Context, generation string) (Owner, error) {
	return c.resolve(ctx, generation, false)
}
func (c *Connections) resolve(ctx context.Context, generation string, refresh bool) (Owner, error) {
	path := filepath.Join(c.catalog.Root, generation+".json")
	before, err := os.Lstat(path)
	if err != nil {
		return Owner{}, errors.Join(ErrInvalid, err)
	}
	// Publication replaces the file: an unchanged one needs no second read, and no other generation's slow
	// owner is waited for.
	c.mu.Lock()
	d, client, published := c.descriptors[generation], c.clients[generation], c.published[generation]
	turn := c.resolving[generation]
	if turn == nil {
		turn = make(chan struct{}, 1)
		c.resolving[generation] = turn
	}
	c.mu.Unlock()
	if !refresh && client != nil && published != nil && published.Mode() == before.Mode() && published.Size() == before.Size() && published.ModTime().Equal(before.ModTime()) {
		return c.routed(generation, d, client), nil
	}
	select {
	case turn <- struct{}{}:
	case <-ctx.Done():
		return Owner{}, ctx.Err()
	}
	defer func() { <-turn }()
	// Taken before the read, so a replacement during it is read again by the next call.
	before, err = os.Lstat(path)
	if err != nil {
		return Owner{}, errors.Join(ErrInvalid, err)
	}
	d, err = Read(path)
	if err != nil {
		return Owner{}, err
	}
	if d.Generation != generation || !sameAccount(d, c.active) {
		return Owner{}, ErrInvalid
	}
	c.mu.Lock()
	client = c.clients[generation]
	connected := client != nil && c.descriptors[generation] == d
	c.mu.Unlock()
	if refresh || !connected {
		client, err = Connect(ctx, d)
	}
	if err != nil {
		if !errors.Is(err, session.ErrOwnerUnavailable) && !errors.Is(err, session.ErrManagerStopped) {
			return Owner{}, err
		}
		if err := c.start(ctx, generation); err != nil {
			return Owner{}, err
		}
		before, err = os.Lstat(path)
		if err != nil {
			return Owner{}, errors.Join(ErrInvalid, err)
		}
		d, err = Read(path)
		if err != nil {
			return Owner{}, err
		}
		if d.Generation != generation || !sameAccount(d, c.active) {
			return Owner{}, ErrInvalid
		}
		client, err = Connect(ctx, d)
		if err != nil {
			return Owner{}, err
		}
	}
	c.mu.Lock()
	if old := c.clients[generation]; old != nil && old != client {
		old.Close()
	}
	c.clients[generation] = client
	c.descriptors[generation] = d
	c.published[generation] = before
	c.mu.Unlock()
	return c.routed(generation, d, client), nil
}

// routed calls one authenticated owner, reconnecting once when it was replaced.
func (c *Connections) routed(generation string, d Descriptor, client *workloadbridge.Client) Owner {
	owner := connectedOwner(d, client)
	call := owner.Call
	owner.Call = func(ctx context.Context, op string, body json.RawMessage) (json.RawMessage, error) {
		result, err := call(ctx, op, body)
		// Only this explicit pre-dispatch fence proves that the operation did
		// not execute. Transport failures may be ambiguous and are never replayed.
		if err != session.ErrManagerStopped {
			if errors.Is(err, session.ErrOwnerUnavailable) {
				c.mu.Lock()
				if c.clients[generation] == client {
					delete(c.clients, generation)
					delete(c.descriptors, generation)
					delete(c.published, generation)
					client.Close()
				}
				c.mu.Unlock()
			}
			return result, err
		}
		fresh, err := c.resolve(ctx, generation, true)
		if err != nil {
			return nil, err
		}
		// One retry only, through the newly authenticated raw connection.
		c.mu.Lock()
		replacement := c.clients[generation]
		c.mu.Unlock()
		if replacement == nil {
			return nil, session.ErrOwnerUnavailable
		}
		_ = fresh
		return replacement.Call(ctx, "session", op, body)
	}
	return owner
}

// activeOwnerGrace is how long the host child waits for its version's sessions process that is still starting (boot,
// a restart) before it starts one itself.
var activeOwnerGrace = 5 * time.Second

// connectActiveOwner connects to this version's sessions process (pb daemon __sessions). One that is not answering
// yet gets activeOwnerGrace, then is started once: start launches it and waits, bounded, for its endpoint.
func connectActiveOwner(ctx context.Context, active Descriptor, start func(context.Context, string) error) (*workloadbridge.Client, error) {
	graceCtx, cancel := context.WithTimeout(ctx, activeOwnerGrace)
	client, err := waitOwner(graceCtx, active)
	cancel()
	if err == nil || ctx.Err() != nil || !errors.Is(err, session.ErrOwnerUnavailable) && !errors.Is(err, context.DeadlineExceeded) {
		return client, err
	}
	if startErr := start(ctx, active.Generation); startErr != nil {
		return nil, fmt.Errorf("%w: %w", ErrSessionsNotStarted, errors.Join(startErr, err))
	}
	return waitOwner(ctx, active)
}

var waitOwner = WaitReady
