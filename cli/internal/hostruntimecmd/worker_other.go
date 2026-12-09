//go:build !darwin && !linux && !windows

package hostruntimecmd

import (
	"context"
	"io"
)

type HostChildHostd struct {
	Socket, StateDir, Executable string
	Token                        []byte
}

func RunHostChildHostd(context.Context, io.Writer, HostChildHostd) error {
	return errHostRuntimeUnsupported
}
func RunSessionsChild(context.Context) error { return errHostRuntimeUnsupported }
func runWorker(context.Context, []string, io.Reader, io.Writer, io.Writer) error {
	return errHostRuntimeUnsupported
}
func runUpdated(context.Context, []string, io.Writer, io.Writer) error {
	return errHostRuntimeUnsupported
}
