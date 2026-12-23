//go:build linux || windows

package machineguard

import "context"

// Linux has no system backup to tell; on Windows the stored key opens on this computer only (splitdns sealCAKey).
func excludeFromBackups(context.Context, string) {}
