package hostruntimecmd

import "path/filepath"

// ForegroundHostdEndpoint is the hostd socket and token file `pb daemon --foreground` gives its hostd for this
// account (root included): <run>/hostd/hostd.sock and <state>/hostd/token. ok is false where the supervisor's
// directories cannot be named (no absolute HOME).
func ForegroundHostdEndpoint(environ func(string) string) (socket, tokenFile string, ok bool) {
	state, run, err := foregroundDirs(environ)
	if err != nil {
		return "", "", false
	}
	return filepath.Join(run, "hostd", "hostd.sock"), filepath.Join(state, "hostd", "token"), true
}
