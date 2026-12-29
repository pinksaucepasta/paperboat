//go:build !darwin

package runtime

import "github.com/pinksaucepasta/paperboat/cli/internal/managedssh"

// managedSSHSources is nil: Linux and Windows route all of 127/8.
func managedSSHSources() *managedssh.SourceKeeper { return nil }
