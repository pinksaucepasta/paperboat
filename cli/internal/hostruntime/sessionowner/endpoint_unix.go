//go:build linux || darwin

package sessionowner

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// endpointServing reports a socket something listens on: a crashed owner leaves its socket file behind.
func endpointServing(path string) bool {
	connection, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		return false
	}
	_ = connection.Close()
	return true
}

// SessionsEndpoint is the socket of the sessions owner for generation, under RunDir()/user, the login user's short
// socket directory: a socket path under the runtime state directory is over the 100-byte limit on macOS
// (/Library/Application Support/...).
func SessionsEndpoint(generation string) string {
	return filepath.Join(statedir.RunDir(), "user", "sessions", generation+".sock")
}
