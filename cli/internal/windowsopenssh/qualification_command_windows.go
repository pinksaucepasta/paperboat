//go:build windows

package windowsopenssh

type qualificationCommandResult struct {
	Output   []byte
	ExitCode int
}
