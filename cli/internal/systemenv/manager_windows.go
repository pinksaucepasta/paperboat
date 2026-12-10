//go:build windows

package systemenv

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const machineEnvironmentKey = `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`

// HostManager is the Windows machine environment: every process started from now on (new ssh
// sessions, services after a restart) gets the values.
// A plain user gets their own environment (HKCU\Environment) instead.
func HostManager(e Env) Manager {
	if e.Home != "" {
		return machineEnvironment{root: registry.CURRENT_USER, path: "Environment"}
	}
	return machineEnvironment{root: registry.LOCAL_MACHINE, path: machineEnvironmentKey}
}

type machineEnvironment struct {
	root registry.Key
	path string
}

// Foreign reports a name already in this environment key that an earlier install did not set
// (Install consults the record first).
func (m machineEnvironment) Foreign(name string) bool {
	if m.root != registry.LOCAL_MACHINE { // a user's own environment is theirs to override, as rc files are on Unix
		return false
	}
	key, err := registry.OpenKey(m.root, m.path, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer key.Close()
	_, _, err = key.GetValue(name, nil)
	return err == nil
}

func admin() bool { return windows.GetCurrentProcessToken().IsElevated() }

func (m machineEnvironment) Set(ctx context.Context, values map[string]string) error {
	if err := budgetSpent(ctx); err != nil {
		return err
	}
	key, err := registry.OpenKey(m.root, m.path, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	var failures []error
	for _, name := range sortedNames(values) {
		if err := budgetSpent(ctx); err != nil {
			failures = append(failures, err)
			break
		}
		if old, _, err := key.GetStringValue(name); err == nil && old == values[name] {
			continue
		}
		failures = append(failures, key.SetStringValue(name, values[name]))
	}
	broadcastEnvironmentChange(ctx)
	return errors.Join(failures...)
}

// UnsetMatching deletes each name only while its value has one of the SHA-256 hashes of the values we set: a
// value an administrator changed since is theirs and stays. A name that is gone or not a string value (not
// one we set) is done; any other read error is returned, so the name stays pending for the next change.
func (m machineEnvironment) UnsetMatching(ctx context.Context, hashes map[string][]string) error {
	if err := budgetSpent(ctx); err != nil {
		return err
	}
	key, err := registry.OpenKey(m.root, m.path, registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	var names []string
	var failures []error
	for _, name := range sortedNames(hashes) {
		current, _, err := key.GetStringValue(name)
		switch {
		case errors.Is(err, registry.ErrNotExist), errors.Is(err, registry.ErrUnexpectedType):
		case err != nil:
			failures = append(failures, fmt.Errorf("read %s from the environment: %w", name, err))
		case slices.Contains(hashes[name], valueHash(current)):
			names = append(names, name)
		}
	}
	key.Close()
	if len(names) > 0 { // nothing of ours left: no write access, no broadcast
		failures = append(failures, m.Unset(ctx, names))
	}
	return errors.Join(failures...)
}

func (m machineEnvironment) Unset(ctx context.Context, names []string) error {
	if err := budgetSpent(ctx); err != nil {
		return err
	}
	key, err := registry.OpenKey(m.root, m.path, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	var failures []error
	for _, name := range names {
		if err := budgetSpent(ctx); err != nil {
			failures = append(failures, err)
			break
		}
		if err := key.DeleteValue(name); err != nil && !errors.Is(err, registry.ErrNotExist) && !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
			failures = append(failures, err)
		}
	}
	broadcastEnvironmentChange(ctx)
	return errors.Join(failures...)
}

var sendMessageTimeout = windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW")

// broadcastEnvironmentChange tells running programs (Explorer) to reread the environment, waiting at most
// 5 s and never past the change's budget (skipped when it is spent).
func broadcastEnvironmentChange(ctx context.Context) {
	wait := 5 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(deadline))
	}
	if wait <= 0 {
		return
	}
	const hwndBroadcast, wmSettingChange, smtoAbortIfHung = 0xffff, 0x001A, 0x0002
	text, err := windows.UTF16PtrFromString("Environment")
	if err != nil {
		return
	}
	var result uintptr
	_, _, _ = sendMessageTimeout.Call(hwndBroadcast, wmSettingChange, 0, uintptr(unsafe.Pointer(text)), smtoAbortIfHung, uintptr(wait.Milliseconds()+1), uintptr(unsafe.Pointer(&result)))
}
