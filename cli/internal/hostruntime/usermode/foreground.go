package usermode

import "os"

// ForegroundChild reports whether this process was started by the pb daemon --foreground supervisor (a container
// without systemd). The supervisor sets Env for every child, root included, while Enabled stays off for root.
// That mode runs no system machine guard, so local machine names are off there, as in Tailscale's userspace mode.
func ForegroundChild() bool { return os.Getenv(Env) == "1" }
