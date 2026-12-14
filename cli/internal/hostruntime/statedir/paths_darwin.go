//go:build darwin

package statedir

func platformBase() string { return "/Library/Application Support/Paperboat" }
func platformRun() string  { return "/var/run/paperboat" }

// rootOnlyGroup: macOS ships /private/var/run root:daemon 0775. wheel (0) and daemon (1) list only root as a member.
func rootOnlyGroup(gid uint32) bool { return gid == 0 || gid == 1 }
