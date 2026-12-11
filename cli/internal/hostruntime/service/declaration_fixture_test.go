package service

import (
	"strings"

	"howett.net/plist"
)

// systemdEscape quotes one ExecStart word the way installed definitions are written and systemdWords reads them back.
func systemdEscape(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `"`, `\"`)
	value = strings.ReplaceAll(value, `%`, `%%`)
	value = strings.ReplaceAll(value, `$`, `$$`)
	return `"` + value + `"`
}

// declarationFixture is the part of an installed definition DeclaredArguments reads: launchd's ProgramArguments or
// systemd's ExecStart.
func declarationFixture(platform, executable string, arguments []string) ([]byte, error) {
	words := append([]string{executable}, arguments...)
	if platform == "darwin" {
		return plist.MarshalIndent(struct {
			Label     string   `plist:"Label"`
			Arguments []string `plist:"ProgramArguments"`
		}{DaemonLabel, words}, plist.XMLFormat, "\t")
	}
	for i, word := range words {
		words[i] = systemdEscape(word)
	}
	return []byte("[Service]\nExecStart=" + strings.Join(words, " ") + "\n"), nil
}
