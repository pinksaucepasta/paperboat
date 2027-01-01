// Package config holds the machine service's settings, paths and resource limits.
package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/shared/clientcaps"
)

type Limits struct {
	StructuredFrameBytes uint64
	TerminalFrameBytes   uint64
	PendingOutputBytes   uint64
	HeartbeatInterval    time.Duration
	MutationDeadline     time.Duration
}

var DefaultLimits = Limits{64 << 10, 256 << 10, 1 << 20, 15 * time.Second, 5 * time.Minute}

type Config struct {
	StateRoot string
	Version   string
	Limits    Limits
	Resources ResourceLimits
}

type ResourceLimits struct {
	MaxSessions            int
	MaxAttachments         int
	MaxInputDecisions      int
	HistoryBytes           uint64
	MaxConcurrentTransfers int
	MaxLeaseTargets        int
	MaxConcurrentProbes    int
	MaxConcurrentOps       int
}

// TerminalCeilingMessage is what a user sees when a machine already runs its ceiling of open
// terminals. The ceiling protects the machine from runaway creation; it is not a plan limit.
func TerminalCeilingMessage() string {
	return fmt.Sprintf("This machine has reached its ceiling of %d open terminals. Close some with `pb session close`, then retry.", CurrentResources().MaxSessions)
}

// DefaultResources is the built-in set; its terminals / attachments / tunnel targets are the
// shared/clientcaps defaults (the server's values, server/internal/limits) and stay the safety ceiling.
var DefaultResources = withCaps(ResourceLimits{MaxInputDecisions: 10_000, HistoryBytes: 64 << 10, MaxConcurrentTransfers: 2, MaxConcurrentProbes: 8, MaxConcurrentOps: 32}, clientcaps.Default())

func withCaps(r ResourceLimits, c clientcaps.Caps) ResourceLimits {
	r.MaxSessions, r.MaxAttachments, r.MaxLeaseTargets = c.MachineTerminals, c.MachineAttachments, c.MachineLeaseTargets
	return r
}

// CurrentResources is DefaultResources with the caps the server sent (clientcaps.Current); a cap the
// server did not send, or sent above the built-in value, keeps the built-in value.
func CurrentResources() ResourceLimits { return withCaps(DefaultResources, clientcaps.Current()) }

func (c Config) Validate() error {
	if c.StateRoot == "" || !filepath.IsAbs(c.StateRoot) {
		return fmt.Errorf("state root must be an absolute path: %w", ErrInvalid)
	}
	if c.Version == "" {
		return fmt.Errorf("version: %w", ErrInvalid)
	}
	if c.Limits.StructuredFrameBytes == 0 || c.Limits.StructuredFrameBytes > DefaultLimits.StructuredFrameBytes ||
		c.Limits.TerminalFrameBytes == 0 || c.Limits.TerminalFrameBytes > DefaultLimits.TerminalFrameBytes ||
		c.Limits.PendingOutputBytes == 0 || c.Limits.PendingOutputBytes > DefaultLimits.PendingOutputBytes ||
		c.Limits.HeartbeatInterval <= 0 ||
		c.Limits.MutationDeadline <= 0 || c.Limits.MutationDeadline > DefaultLimits.MutationDeadline {
		return fmt.Errorf("limits exceed protocol bounds: %w", ErrInvalid)
	}
	resources := c.Resources
	if resources == (ResourceLimits{}) {
		resources = DefaultResources
	}
	if resources.MaxSessions < 1 || resources.MaxSessions > DefaultResources.MaxSessions || resources.MaxAttachments < 1 || resources.MaxAttachments > DefaultResources.MaxAttachments || resources.MaxInputDecisions < 1 || resources.MaxInputDecisions > 100_000 || resources.HistoryBytes < 1 || resources.HistoryBytes > 64<<20 || resources.MaxConcurrentTransfers < 1 || resources.MaxConcurrentTransfers > 16 || resources.MaxLeaseTargets < 1 || resources.MaxLeaseTargets > DefaultResources.MaxLeaseTargets || resources.MaxConcurrentProbes < 1 || resources.MaxConcurrentProbes > 64 || resources.MaxConcurrentOps < 1 || resources.MaxConcurrentOps > 256 {
		return fmt.Errorf("resource limits exceed runtime bounds: %w", ErrInvalid)
	}
	return nil
}

func FromEnv(version string, environ func(string) string) (Config, error) {
	root := environ(RuntimeRootEnv)
	if statedir.Privileged() {
		root = "" // root takes its state location only from the fixed layout
	}
	if root == "" {
		var err error
		root, err = DefaultStateRoot(environ)
		if err != nil {
			return Config{}, err
		}
	}
	c := Config{StateRoot: root, Version: version, Limits: DefaultLimits, Resources: CurrentResources()}
	return c, c.Validate()
}

// RuntimeRootEnv overrides the runtime state root for a process that is not root (tests, a login user's tools).
const RuntimeRootEnv = "PAPERBOAT_RUNTIME_STATE_ROOT"

// DefaultStateRoot is the machine's runtime state root, statedir.RuntimeDir(). It does not depend on the
// environment; environ is accepted for callers that pass one.
func DefaultStateRoot(func(string) string) (string, error) {
	return statedir.RuntimeDir(), nil
}

// RuntimeRoot is the runtime state root: PAPERBOAT_RUNTIME_STATE_ROOT for a process that is not root, else
// statedir.RuntimeDir().
func RuntimeRoot() string {
	if root := statedir.UserOverride(RuntimeRootEnv); root != "" {
		return root
	}
	return statedir.RuntimeDir()
}

var ErrInvalid = errors.New("invalid configuration")
