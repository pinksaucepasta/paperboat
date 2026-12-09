//go:build windows

package windowsopenssh

import "github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"

// withoutServiceSecurity drops the SYSTEM-owned descriptor: a test checks the write order, and setting SYSTEM as owner
// needs a service's privileges.
func withoutServiceSecurity(options atomicfile.Options) atomicfile.Options {
	options.SecurityDescriptor = ""
	return options
}
