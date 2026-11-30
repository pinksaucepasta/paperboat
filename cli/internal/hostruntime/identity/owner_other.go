//go:build !unix

package identity

import "github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"

func (s *Store) writeOptions() atomicfile.Options { return atomicfile.CurrentOwnerOptions(0o600) }
