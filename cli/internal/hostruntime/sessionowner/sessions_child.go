package sessionowner

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// SessionsGeneration names the one sessions child (pb daemon __sessions) of the one-service design. It is fixed, not
// derived from the binary: the sessions child outlives updates and restarts of paperboatd and the host child, and
// the host child finds it again by this name after its own restart.
const SessionsGeneration = "5e5510a5000000000000000000000001"

// SessionsInstance is the descriptor instance of the sessions child.
const SessionsInstance = "system"

// SessionsCatalogRoot holds the sessions child's descriptor, under the login user's runtime state.
func SessionsCatalogRoot() string { return filepath.Join(statedir.RuntimeDir(), "sessions") }

// SessionsDescriptorPath is the sessions child's descriptor file.
func SessionsDescriptorPath() string {
	return filepath.Join(SessionsCatalogRoot(), SessionsGeneration+".json")
}

// PublishSessions writes the sessions child's descriptor (owner-only) for the host child to find.
func PublishSessions(d Descriptor) error {
	if d.Generation != SessionsGeneration || d.Validate() != nil {
		return ErrInvalid
	}
	if err := os.MkdirAll(SessionsCatalogRoot(), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return atomicfile.Write(SessionsDescriptorPath(), data, atomicfile.Options{Mode: 0o600})
}

// WaitSessions is the start function the host child gives its session connections: paperboatd starts the sessions
// child (and adopts a running one), so the host child only waits for its endpoint to appear.
func WaitSessions(ctx context.Context, generation string) error {
	if generation != SessionsGeneration {
		return ErrInvalid
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		d, err := Read(SessionsDescriptorPath())
		if err == nil {
			if _, statErr := os.Stat(d.Endpoint); statErr == nil {
				return nil
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
