package pty

import "github.com/pinksaucepasta/paperboat/shared/vaultprotocol"

// A process gets a full team, personal and machine place of variables (nothing refuses them later than where they are
// set), the owner's own environment and explicit overrides. macOS starts nothing with more than 1 MiB.
const (
	MaximumProcessEnvironmentEntryBytes = 128 + 1 + 32_767
	MaximumProcessEnvironmentBytes      = 3*vaultprotocol.MaximumScopeBytes + 128<<10
)
