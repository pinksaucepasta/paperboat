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
	HostdSocket     string
	UpdaterSocket   string
}

// darwinRunRoot holds the daemons' socket directories on macOS. It is not /var/run: boot clears that, launchd cannot
// recreate directories as systemd's RuntimeDirectory= does, and hostd (the enrolled account) cannot create one there.
// The installer makes it once, as root, and it survives reboots.
const darwinRunRoot = "/Library/Application Support/Paperboat/run"

// DefaultLayout returns the fixed, supported native host layout. Windows uses
// a named pipe rather than pretending a filesystem socket is secure there.
func DefaultLayout(platform string) (Layout, error) {
	var installRoot, updateStateRoot, socketRoot, updaterSocketRoot string
	switch platform {
	case "linux":
		installRoot = "/usr/local/libexec/paperboat"
		updateStateRoot = "/var/lib/paperboat-updated"
		socketRoot = "/run/paperboat-hostd"
		updaterSocketRoot = "/run/paperboat-updated"
	case "darwin":
		installRoot = "/Library/PrivilegedHelperTools/Paperboat"
		updateStateRoot = "/Library/Application Support/Paperboat/updated"
		// Not /var/run: boot clears it, and hostd runs as the enrolled account, which cannot recreate its
		// socket directory there (root:daemon 0775). The installer creates this parent once, as root.
		socketRoot = darwinRunRoot + "/paperboat-hostd"
		updaterSocketRoot = darwinRunRoot + "/paperboat-updated"
	case "windows":
		installRoot = `C:\Program Files\Paperboat`
		updateStateRoot = `C:\ProgramData\Paperboat\updated`
		socketRoot = `\\.\pipe\Paperboat`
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
		HostdSocket:     join(socketRoot, "hostd.sock"),
		UpdaterSocket:   join(updaterSocketRoot, "control.sock"),
	}
	if platform == "windows" {
		layout.Binary += ".exe"
		layout.BinaryRollback += ".exe"
		layout.BinaryStaged += ".exe"
		layout.HostdSocket = `\\.\pipe\PaperboatHostd`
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
		l.UpdateStateRoot, l.HostdSocket, l.UpdaterSocket,
	} {
		if !absoluteForPlatform(l.Platform, path) {
			return ErrInvalidDefinition
		}
	}
	if l.Platform != "windows" && (path.Dir(l.HostdSocket) == l.UpdateStateRoot || path.Dir(l.HostdSocket) == l.ReleasesRoot) {
		return ErrInvalidDefinition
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

// windowsServiceLabels are what the Services app and system dialogs show for a service. The service
// name (the SCM key) stays PaperboatXxx; people see "Paperboat (<role>)".
func windowsServiceLabels(kind string) (displayName, description string) {
	switch kind {
	case HostdKind:
		return "Paperboat (supervisor)", "Paperboat stable host supervisor"
	case CarrierKind:
		return "Paperboat (carrier)", "Paperboat independent native carrier"
	case UpdaterKind:
		return "Paperboat (updater)", "Paperboat signed update service"
	case DaemonKind:
		return "Paperboat (daemon)", "Paperboat local daemon"
	}
	return "Paperboat (runtime)", "Paperboat host runtime"
}
