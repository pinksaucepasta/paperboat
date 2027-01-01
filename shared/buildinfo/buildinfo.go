// Package buildinfo names the release and the source commit a program was built from. Release builds set both with -ldflags.
package buildinfo

// Version is the release, like 2026.01.02.3.
var Version = "development"

// Commit is the source commit's 40 hex digits; "unknown" in a build from a checkout.
var Commit = "unknown"

// Line is what a program prints as its version.
func Line(program string) string {
	if Commit == "" || Commit == "unknown" {
		return program + " " + Version
	}
	return program + " " + Version + " (revision " + Commit + ")"
}
