//go:build windows

package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func windowsConfiguredServiceName(config Config) string {
	switch config.Kind {
	case DaemonKind:
		return WindowsLocalDaemonName
	case ConfigKind:
		return "PaperboatRuntimeConfig"
	}
	return ""
}

func validateWindowsDirectoryNoReparse(path string) error {
	if !filepath.IsAbs(path) {
		return ErrInvalidDefinition
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return ErrInvalidDefinition
	}
	attributes, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
	if err != nil || attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errors.Join(ErrInvalidDefinition, err)
	}
	return nil
}

func validateWindowsAncestorDirectories(path string, allowMissingTail bool) error {
	if !filepath.IsAbs(path) {
		return ErrInvalidDefinition
	}
	current := filepath.Dir(filepath.Clean(path))
	for {
		err := validateWindowsDirectoryNoReparse(current)
		if errors.Is(err, os.ErrNotExist) && allowMissingTail {
			parent := filepath.Dir(current)
			if parent == current {
				return nil
			}
			current = parent
			continue
		}
		if err != nil {
			return err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return nil
		}
		current = parent
	}
}

func validateWindowsRegularFileNoReparse(path string, allowMissing bool) error {
	if !filepath.IsAbs(path) {
		return ErrInvalidDefinition
	}
	if err := validateWindowsAncestorDirectories(path, allowMissing); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.Join(ErrInvalidDefinition, err)
		}
		return err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && allowMissing {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return errors.Join(ErrInvalidDefinition, err)
	}
	attributes, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
	if err != nil || attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errors.Join(ErrInvalidDefinition, err)
	}
	return nil
}

func safeExecutableWindows(path string) error {
	return validateWindowsExecutable(path, false)
}

func validateWindowsExecutable(path string, allowMissing bool) error {
	if !filepath.IsAbs(path) || !strings.EqualFold(filepath.Ext(path), ".exe") {
		return ErrInvalidDefinition
	}
	return validateWindowsRegularFileNoReparse(path, allowMissing)
}

// WindowsRecoveryResetSeconds is how long a Paperboat service must run without failing before SCM starts its
// recovery actions from the first again. A day-long window made a few crashes spread over a day use up a policy
// that ends in NoAction (OpenSSH), leaving the service stopped. Prior art: tailscale
// cmd/tailscaled/install_windows.go resetPeriodSecs = 60.
const WindowsRecoveryResetSeconds = 60

// WindowsStopRefusalIsTransient reports a Stop refusal the stop loops send again on their next turn: a service
// mid-transition (start pending, controls not yet accepted) answers 1061, or 1052 ERROR_INVALID_SERVICE_CONTROL
// (GO-4J, main b5d6167920); one that already stopped answers 1062.
func WindowsStopRefusalIsTransient(err error) bool {
	return errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) || errors.Is(err, windows.ERROR_SERVICE_CANNOT_ACCEPT_CTRL) ||
		errors.Is(err, windows.ERROR_SERVICE_REQUEST_TIMEOUT) || errors.Is(err, windows.ERROR_INVALID_SERVICE_CONTROL)
}

// stopped: systemd units do not exist on Windows.
func (SystemdController) stopped(context.Context) bool { return false }
