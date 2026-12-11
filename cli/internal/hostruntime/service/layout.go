package service

import (
	"path"
	"strings"
)

// Layout is the fixed, root-owned layout used by Paperboat host installations.
// There is exactly one executable. Services invoke Binary through the explicit
// daemon entry point, and the updater atomically rotates Binary through the two
// release slots below. Callers cannot provide an install root: accepting one
// would turn the privileged updater into a generic file writer.
type Layout struct {
	Platform string

	InstallRoot    string
	ReleasesRoot   string
	Binary         string
	BinaryRollback string
	BinaryStaged   string

	UpdateStateRoot string
	UpdaterSocket   string
}

// DaemonLogPath is where launchd writes the macOS daemon's output: the user's Library/Logs (Console.app
// lists it); /var/log is root's. The daemon keeps it bounded itself (localdaemon.KeepDaemonLogBounded).
func DaemonLogPath(home string) string {
	return path.Join(home, "Library", "Logs", "Paperboat", "paperboatd.log") // a macOS path on any build host
}

// The SCM identities of the system install's one-per-host services. Whoever registers, queries, stops or removes
// one of them names it through these.
const (
	WindowsUpdaterName     = "PaperboatUpdated"
	WindowsActivatorName   = "PaperboatUpdateActivator"
	WindowsLocalDaemonName = "PaperboatLocalDaemon"
)

// darwinRunRoot holds the daemons' socket directories on macOS. It is not /var/run: boot clears that, launchd cannot
// recreate directories as systemd's RuntimeDirectory= does, and hostd (the enrolled account) cannot create one there.
// The installer makes it once, as root, and it survives reboots.
const darwinRunRoot = "/Library/Application Support/Paperboat/run"

// DefaultLayout returns the fixed, supported native host layout. Windows uses
// a named pipe rather than pretending a filesystem socket is secure there.
func DefaultLayout(platform string) (Layout, error) {
	var installRoot, updateStateRoot, updaterSocketRoot string
	switch platform {
	case "linux":
		installRoot = "/usr/local/libexec/paperboat"
		updateStateRoot = "/var/lib/paperboat-updated"
		updaterSocketRoot = "/run/paperboat-updated"
	case "darwin":
		installRoot = "/Library/PrivilegedHelperTools/Paperboat"
		updateStateRoot = "/Library/Application Support/Paperboat/updated"
		// Not /var/run: boot clears it, and the enrolled account cannot recreate a socket
		// directory there. The installer creates this parent once, as root.
		updaterSocketRoot = darwinRunRoot + "/paperboat-updated"
	case "windows":
		installRoot = `C:\Program Files\Paperboat`
		updateStateRoot = `C:\ProgramData\Paperboat\updated`
		updaterSocketRoot = updateStateRoot
	default:
		return Layout{}, ErrUnsupportedPlatform
	}
	join := path.Join
	if platform == "windows" {
		join = windowsPathJoin
	}
	releasesRoot := join(installRoot, "releases")
	layout := Layout{
		Platform: platform,

		InstallRoot:    installRoot,
		ReleasesRoot:   releasesRoot,
		Binary:         join(installRoot, "bin", "pb"),
		BinaryRollback: join(releasesRoot, "pb.rollback"),
		BinaryStaged:   join(releasesRoot, "pb.staged"),

		UpdateStateRoot: updateStateRoot,
		UpdaterSocket:   join(updaterSocketRoot, "control.sock"),
	}
	if platform == "windows" {
		layout.Binary += ".exe"
		layout.BinaryRollback += ".exe"
		layout.BinaryStaged += ".exe"
		layout.UpdaterSocket = `\\.\pipe\PaperboatUpdatedControl`
	}
	if err := layout.Validate(); err != nil {
		return Layout{}, err
	}
	return layout, nil
}

func (l Layout) Validate() error {
	if l.Platform != "linux" && l.Platform != "darwin" && l.Platform != "windows" {
		return ErrUnsupportedPlatform
	}
	for _, path := range []string{
		l.InstallRoot, l.ReleasesRoot, l.Binary, l.BinaryRollback, l.BinaryStaged,
		l.UpdateStateRoot, l.UpdaterSocket,
	} {
		if !absoluteForPlatform(l.Platform, path) {
			return ErrInvalidDefinition
		}
	}
	for _, path := range []string{l.BinaryRollback, l.BinaryStaged} {
		if !withinForPlatform(l.Platform, l.ReleasesRoot, path) {
			return ErrInvalidDefinition
		}
	}
	if !withinForPlatform(l.Platform, l.InstallRoot, l.ReleasesRoot) || !withinForPlatform(l.Platform, l.InstallRoot, l.Binary) {
		return ErrInvalidDefinition
	}
	paths := []string{l.Binary, l.BinaryRollback, l.BinaryStaged}
	seen := make(map[string]struct{}, len(paths))
	for _, value := range paths {
		key := value
		if l.Platform == "windows" {
			key = strings.ToLower(value)
		}
		if _, ok := seen[key]; ok {
			return ErrInvalidDefinition
		}
		seen[key] = struct{}{}
	}
	return nil
}

func absoluteForPlatform(platform, value string) bool {
	if platform != "windows" {
		return pathpkgIsCleanAbsolute(value)
	}
	return len(value) >= 3 && ((value[0] >= 'A' && value[0] <= 'Z') || (value[0] >= 'a' && value[0] <= 'z')) && value[1] == ':' && value[2] == '\\' || strings.HasPrefix(value, `\\.\pipe\`)
}

func windowsPathJoin(elements ...string) string {
	result := ""
	for _, element := range elements {
		if result == "" {
			result = strings.TrimRight(element, `\`)
			continue
		}
		result += `\` + strings.Trim(element, `\`)
	}
	return result
}

func withinForPlatform(platform, root, value string) bool {
	if platform != "windows" {
		if !pathpkgIsCleanAbsolute(root) || !pathpkgIsCleanAbsolute(value) {
			return false
		}
		root = strings.TrimRight(root, "/") + "/"
		return strings.HasPrefix(value, root)
	}
	root = strings.TrimRight(strings.ToLower(root), `\`) + `\`
	return strings.HasPrefix(strings.ToLower(value), root)
}

func pathpkgIsCleanAbsolute(value string) bool {
	return path.IsAbs(value) && path.Clean(value) == value
}
