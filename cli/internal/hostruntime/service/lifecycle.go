package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

var (
	ErrLifecycleInvalid  = errors.New("invalid service lifecycle configuration")
	ErrLifecycleNotReady = errors.New("native service did not become ready")
	// ErrServiceDisabled: the declaration was written but the owner disabled the job, so it was not started.
	ErrServiceDisabled = errors.New("the Paperboat service is disabled; the new version runs once it is enabled")
	// ErrLifecycleRollbackIncomplete is a failed operation whose rollback did not finish: the previous version is
	// not known to be back.
	ErrLifecycleRollbackIncomplete = errors.New("restoring the previous state did not finish")
)

// RollbackIncomplete tags a failed restore step (nil stays nil): the previous state is then not known to be back.
func RollbackIncomplete(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrLifecycleRollbackIncomplete, err)
}

const maxNativeServiceDefinitionSize = 128 << 10

// nativeServiceOperationTimeout matches systemd's DefaultTimeoutStartSec (90 s).
// At 30 s, systemctl was killed while the test host update service was still
// starting (34.7 s with the SD card busy) and the whole update failed.
const nativeServiceOperationTimeout = 90 * time.Second

func nativeServiceContext(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if ctx == nil {
		return nil, nil, ErrLifecycleInvalid
	}
	operationCtx, cancel := context.WithTimeout(ctx, nativeServiceOperationTimeout)
	return operationCtx, cancel, nil
}

type NativeControllerStatus struct {
	Registered bool
	Enabled    bool
	Running    bool
	Ready      bool
}

// NativeLifecycleController exposes only native service-manager operations.
// Readiness must mean the manager observed the service-specific ready state,
// not merely that a process exists.
type NativeLifecycleController interface {
	Controller
	Inspect(context.Context, string) (NativeControllerStatus, error)
	Enable(context.Context, string) error
	Disable(context.Context, string) error
	Start(context.Context, string) error
	Stop(context.Context, string) error
}

func readNativeDefinition(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() <= 0 || info.Size() > maxNativeServiceDefinitionSize {
		return nil, ErrLifecycleInvalid
	}
	definition, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(definition) == 0 || len(definition) > maxNativeServiceDefinitionSize {
		return nil, ErrLifecycleInvalid
	}
	return definition, nil
}
