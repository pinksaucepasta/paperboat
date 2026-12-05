package hostruntimecmd

import (
	"os"
	"path"
	"strconv"
	"strings"
)

func processExecutable(pid int) (string, error) {
	return os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
}

// processUnit is the systemd unit whose cgroup holds pid ("" outside any service unit).
func processUnit(pid int) string {
	body, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cgroup")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		if unit := path.Base(line); strings.HasSuffix(unit, ".service") {
			return unit
		}
	}
	return ""
}
