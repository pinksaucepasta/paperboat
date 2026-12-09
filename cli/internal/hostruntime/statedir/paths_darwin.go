//go:build darwin

package statedir

func platformBase() string { return "/Library/Application Support/Paperboat" }
func platformRun() string  { return "/var/run/paperboat" }

const isDarwin = true
