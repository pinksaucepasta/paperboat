package commandhint

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Rewrite rewrites "Run `pb ...`" style hints to the absolute path of this
// executable when `pb` on PATH does not resolve to it. A fresh install puts pb in
// ~/.local/bin, which the shell that ran the installer usually lacks; telling the user
// to run `pb bugreport` there only yields "command not found" (Tailscale and NetBird
// installers likewise name a working command).
func Rewrite(message string) string {
	self := invokedExecutable()
	if !namedPB(self) || pbOnPathIs(self, exec.LookPath) {
		return message
	}
	return rewritePBCommands(message, self)
}

func invokedExecutable() string {
	if len(os.Args) > 0 && filepath.IsAbs(os.Args[0]) {
		return filepath.Clean(os.Args[0])
	}
	if path, err := os.Executable(); err == nil {
		return path
	}
	return ""
}

func pbOnPathIs(self string, lookPath func(string) (string, error)) bool {
	found, err := lookPath("pb")
	if err != nil {
		return false
	}
	if found, err = filepath.Abs(found); err != nil {
		return false
	}
	if absolute, err := filepath.Abs(self); err == nil {
		self = absolute
	}
	if found == self {
		return true
	}
	a, errA := filepath.EvalSymlinks(found)
	b, errB := filepath.EvalSymlinks(self)
	return errA == nil && errB == nil && a == b
}

func rewritePBCommands(message, self string) string {
	quoted := self
	if strings.ContainsAny(self, " \t'\"") {
		quoted = "'" + strings.ReplaceAll(self, "'", `'\''`) + "'"
	}
	message = strings.ReplaceAll(message, "`pb ", "`"+quoted+" ")
	message = strings.ReplaceAll(message, "`pb`", "`"+quoted+"`")
	for _, verb := range []string{"Run pb ", "run pb ", "Use pb ", "use pb ", "rerun pb ", "retry pb "} {
		message = strings.ReplaceAll(message, verb, verb[:len(verb)-3]+quoted+" ")
	}
	return message
}

// namedPB reports whether the executable is invoked as pb itself; only then is "`pb ...`" the same program. A test
// binary or a renamed copy keeps the hints unchanged.
func namedPB(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	return path != "" && (base == "pb" || base == "pb.exe")
}
