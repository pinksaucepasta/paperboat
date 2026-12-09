//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"fmt"
	"io"
)

// ExecuteHostService: Unix has no root host service; keep-awake is part of paperboatd (pb daemon).
// TODO(l9-p3): drop the __runtime-host-service registration on Unix from main.go.
func ExecuteHostService(_ context.Context, _ []string, stderr io.Writer) int {
	fmt.Fprintln(stderr, "pb: the host service is part of pb daemon now")
	return 2
}
