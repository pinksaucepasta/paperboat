// Package devicetype is the one list of machine icons: the device kinds the daemon detects (copied from T3 Code's
// EnvironmentMachineKind, ~/ref/t3code/packages/contracts/src/environment.ts, plus raspberry-pi and phone) and the
// operating-system logos a person can pick instead. The server stores and validates them; the console and the app
// show them and read the same list from the server's OpenAPI enum (a server test keeps that enum equal to All).
package devicetype

// Device kinds: what the daemon detects.
const (
	Laptop      = "laptop"
	Desktop     = "desktop"
	Server      = "server"
	Cloud       = "cloud" // a virtual machine (T3 Code's "Cloud VM")
	MacMini     = "mac-mini"
	MacStudio   = "mac-studio"
	RaspberryPi = "raspberry-pi" // any single-board computer
	Phone       = "phone"
)

// Operating-system logos: chosen by a person; the daemon reports Linux only for WSL, as T3 Code does.
const (
	Linux   = "linux"
	MacOS   = "macos"
	Windows = "windows"
	Android = "android"
)

// All is every id, in the order pickers show them (device kinds, then the OS logos).
var All = []string{
	Laptop, Desktop, Server, Cloud, MacMini, MacStudio, RaspberryPi, Phone,
	Linux, MacOS, Windows, Android,
}

// Valid reports whether s is one of All. The empty string (unknown, or "automatic" for an override) is not an id.
func Valid(s string) bool {
	for _, t := range All {
		if s == t {
			return true
		}
	}
	return false
}
