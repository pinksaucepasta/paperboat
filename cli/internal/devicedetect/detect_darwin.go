//go:build darwin

package devicedetect

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

func detect() string {
	if k := appleKind(ioregProductName(probe("/usr/sbin/ioreg", "-rd1", "-n", "product"))); k != "" {
		return k
	}
	return appleKind(probe("/usr/sbin/sysctl", "-n", "hw.model")) // Intel Macs have no product-name
}

// probe runs a command for at most 5 s and returns its trimmed stdout, or "" on any failure.
func probe(name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
