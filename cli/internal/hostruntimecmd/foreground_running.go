package hostruntimecmd

// ForegroundRunning reports a pb daemon --foreground supervisor running on this machine (a container).
func ForegroundRunning() bool { return foregroundRunning() }
