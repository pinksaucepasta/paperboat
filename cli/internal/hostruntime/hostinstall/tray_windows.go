//go:build windows

package hostinstall

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// The app on Windows: Paperboat.exe beside pb.exe in Program Files\Paperboat\bin (the folder's protected access list
// is inherited: administrators write, every user runs), the machine's Run value that starts it at each sign-in, and
// a Start menu shortcut to start it again after Quit. Windows names a notification and the Startup apps entry after
// the file, so it is Paperboat.exe. Variables for tests.
var (
	trayRunKey    = `Software\Microsoft\Windows\CurrentVersion\Run`
	trayStartMenu = func() (string, error) {
		data, err := windows.KnownFolderPath(windows.FOLDERID_CommonPrograms, 0)
		if err != nil {
			return "", err
		}
		return filepath.Join(data, "Paperboat.lnk"), nil
	}
	trayHasDesktop = func() bool {
		root, err := windows.GetSystemWindowsDirectory()
		return err == nil && exists(filepath.Join(root, "explorer.exe")) // Server Core and containers have no shell
	}
)

const trayRunValue = "Paperboat"

// TrayExecutable is where EnsureTray places the menu bar app.
func TrayExecutable() string { return trayWindowsExecutable() }

func trayWindowsExecutable() string {
	return filepath.Join(filepath.Dir(installedBinaryPath()), "Paperboat.exe")
}

// TrayPossible reports whether this pb carries the app and the computer has a desktop shell.
func TrayPossible() bool { return len(trayPayload()) > 0 && trayHasDesktop() }

// placeTray places this pb's app, its Run value and its Start menu shortcut.
func placeTray(context.Context) error {
	if !TrayPossible() {
		return nil
	}
	payload := trayPayload()
	executable := trayWindowsExecutable()
	removeReplacedTrays(filepath.Dir(executable))
	result := placeTrayExecutable(executable, payload)
	result = errors.Join(result, setTrayRunValue(`"`+executable+`" --login`))
	if link, err := trayStartMenu(); err != nil {
		result = errors.Join(result, err)
	} else if current, err := os.ReadFile(link); err != nil || !bytes.Equal(current, trayShortcut(executable)) {
		result = errors.Join(result, os.WriteFile(link, trayShortcut(executable), 0o644))
	}
	return result
}

// placeTrayExecutable writes payload to executable unless it is already there. A running copy cannot be overwritten,
// so it is renamed aside first (it keeps running and is deleted at the next placement or restart).
func placeTrayExecutable(executable string, payload []byte) error {
	if current, err := os.ReadFile(executable); err == nil && bytes.Equal(current, payload) {
		return nil
	}
	staged := executable + ".new"
	_ = os.Remove(staged)
	if err := os.WriteFile(staged, payload, 0o755); err != nil {
		return fmt.Errorf("writing %s: %w", staged, err)
	}
	aside := ""
	if exists(executable) {
		aside = filepath.Join(filepath.Dir(executable), "Paperboat.old-"+strconv.FormatInt(time.Now().UnixNano(), 10)+".exe")
		if err := windows.MoveFileEx(windows.StringToUTF16Ptr(executable), windows.StringToUTF16Ptr(aside), 0); err != nil {
			return errors.Join(fmt.Errorf("moving the running %s aside: %w", executable, err), os.Remove(staged))
		}
	}
	if err := windows.MoveFileEx(windows.StringToUTF16Ptr(staged), windows.StringToUTF16Ptr(executable), windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		result := fmt.Errorf("placing %s: %w", executable, err)
		if aside != "" { // put the previous app back, so the Run value and shortcut keep working
			result = errors.Join(result, windows.MoveFileEx(windows.StringToUTF16Ptr(aside), windows.StringToUTF16Ptr(executable), 0))
		}
		return errors.Join(result, os.Remove(staged))
	}
	return nil
}

// removeReplacedTrays deletes the copies placeTrayExecutable moved aside; one still running goes at the restart.
func removeReplacedTrays(dir string) {
	matches, _ := filepath.Glob(filepath.Join(dir, "Paperboat.old-*.exe"))
	for _, path := range matches {
		if os.Remove(path) != nil {
			_ = windows.MoveFileEx(windows.StringToUTF16Ptr(path), nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
		}
	}
}

func setTrayRunValue(command string) error {
	key, _, err := registry.CreateKey(registry.LOCAL_MACHINE, trayRunKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("opening the Run key: %w", err)
	}
	defer key.Close()
	if current, _, err := key.GetStringValue(trayRunValue); err == nil && current == command {
		return nil
	}
	return key.SetStringValue(trayRunValue, command)
}

// removeTray stops every running copy of the app and removes it, its Run value and its Start menu shortcut.
func removeTray(context.Context) error {
	result := terminateInstalledProcesses(trayWindowsExecutable())
	// Copies moved aside by an update may still run (until their restart): stop them too.
	replaced, _ := filepath.Glob(filepath.Join(filepath.Dir(trayWindowsExecutable()), "Paperboat.old-*.exe"))
	for _, path := range replaced {
		result = errors.Join(result, terminateInstalledProcesses(path))
	}
	if key, err := registry.OpenKey(registry.LOCAL_MACHINE, trayRunKey, registry.SET_VALUE); err == nil {
		if err := key.DeleteValue(trayRunValue); err != nil && !errors.Is(err, registry.ErrNotExist) {
			result = errors.Join(result, err)
		}
		key.Close()
	}
	if link, err := trayStartMenu(); err == nil {
		if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, err)
		}
	}
	// The files go too (an install that turned the menu bar off). One still held is moved aside first and goes at the
	// restart under that name, so an app placed again at the same path meanwhile is never deleted with it.
	dir := filepath.Dir(trayWindowsExecutable())
	removeReplacedTrays(dir)
	if err := os.Remove(trayWindowsExecutable()); err != nil && !errors.Is(err, os.ErrNotExist) {
		aside := filepath.Join(dir, "Paperboat.old-"+strconv.FormatInt(time.Now().UnixNano(), 10)+".exe")
		if windows.MoveFileEx(windows.StringToUTF16Ptr(trayWindowsExecutable()), windows.StringToUTF16Ptr(aside), 0) == nil {
			removeReplacedTrays(dir)
		}
	}
	return result
}
