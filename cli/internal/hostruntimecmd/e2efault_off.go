//go:build !pbe2efault

package hostruntimecmd

import "context"

// e2eHostdFault is the test-only hostd fault seam. Release and normal builds never carry the pbe2efault tag, so
// this no-op is what ships.
func e2eHostdFault(context.Context) (bool, error) { return false, nil }
