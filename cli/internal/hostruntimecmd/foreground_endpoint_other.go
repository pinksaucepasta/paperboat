//go:build !linux

package hostruntimecmd

// ForegroundHostdEndpoint is only meaningful on Linux without systemd.
func ForegroundHostdEndpoint(func(string) string) (socket, tokenFile string, ok bool) {
	return "", "", false
}
