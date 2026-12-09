//go:build linux

package statedir

func platformBase() string { return "/var/lib/paperboat" }
func platformRun() string  { return "/run/paperboat" }

const isDarwin = false
