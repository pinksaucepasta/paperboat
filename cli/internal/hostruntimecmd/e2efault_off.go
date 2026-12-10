//go:build !pbe2efault

package hostruntimecmd

import (
	"context"
	"io"
)

// E2EHostChildFault is the test-only host child fault seam. Release and normal builds never carry the pbe2efault tag,
// so this no-op is what ships.
func E2EHostChildFault(context.Context, io.Reader) error { return nil }
