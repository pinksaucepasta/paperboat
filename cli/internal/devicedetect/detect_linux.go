//go:build linux

package devicedetect

import (
	"io"
	"os"
	"strings"
)

const dmiRoot = "/sys/class/dmi/id/"

func detect() string {
	return linuxKind(
		readSmall("/proc/sys/kernel/osrelease"), readSmall("/proc/device-tree/model"),
		readSmall(dmiRoot+"chassis_type"), readSmall(dmiRoot+"sys_vendor"), readSmall(dmiRoot+"product_name"),
	)
}

// readSmall returns a sysfs/procfs file's first 4 KiB trimmed, or "" when it is missing or unreadable.
func readSmall(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 4096))
	return strings.Trim(string(b), "\x00\r\n\t ")
}
