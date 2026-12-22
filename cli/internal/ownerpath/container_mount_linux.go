package ownerpath

import (
	"os"
	"strings"
)

// mountInfoPath is proc(5)'s list of this process's mounts; a variable for tests.
var mountInfoPath = "/proc/self/mountinfo"

// containerMount reports a mount point below a container's root, which is an overlay (Docker, containerd, CRI-O and
// Podman). The list has real paths only, so a path through a link is never one.
func containerMount(path string) bool {
	content, err := os.ReadFile(mountInfoPath)
	if err != nil {
		return false
	}
	container, mounted := false, false
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for line := range strings.Lines(string(content)) {
		mount, system, ok := strings.Cut(line, " - ")
		fields, kind := strings.Fields(mount), strings.Fields(system)
		if !ok || len(fields) < 5 || len(kind) == 0 {
			continue
		}
		switch unescape.Replace(fields[4]) {
		case "/":
			container = kind[0] == "overlay" || kind[0] == "fuse.fuse-overlayfs"
		case path:
			mounted = true
		}
	}
	return container && mounted
}
