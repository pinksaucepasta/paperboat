package main

import (
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
)

// curlShells are the shells a curl command can be written for. A visitor chose the address, headers and body, so each
// shell needs its own quoting: what is inert in one runs in another.
var curlShells = []string{"bash", "powershell", "cmd"}

// localCurlShell is the shell most people of this system paste into.
func localCurlShell() string {
	if runtime.GOOS == "windows" {
		return "powershell"
	}
	return "bash"
}

// captureCurl is a command that sends the captured request again from any machine, through the public address
// (console/lib/inspector/curl.ts writes the same ones).
func captureCurl(record inspectorCapture, shell string) (string, error) {
	switch {
	case record.RequestBodyEnc == "base64":
		return "", errors.New("this request has a binary body, which a curl command can't carry; use replay")
	case record.RequestBodyState == "truncated" || record.RequestBody == "" && record.RequestBytes > 0:
		return "", errors.New("the request body was not kept in full, so a curl command would send something else")
	}
	type option struct{ flag, name, value string }
	var options []option
	if record.Method != "GET" || record.RequestBody != "" {
		options = append(options, option{"-X ", "request", record.Method})
	}
	options = append(options, option{"", "url", publicCaptureURL(record)})
	for _, name := range slices.Sorted(maps.Keys(record.RequestHeaders)) {
		if !curlHeader(name) {
			continue
		}
		for _, value := range record.RequestHeaders[name] {
			options = append(options, option{"-H ", "header", name + ": " + value})
		}
	}
	if record.RequestBody != "" {
		options = append(options, option{"--data-raw ", "data-raw", record.RequestBody})
	}
	quote, next := bashQuote, " \\\n  "
	switch shell {
	case "powershell":
		quote, next = curlConfigQuote, "\n"
	case "cmd":
		quote, next = cmdQuote, " ^\n  "
	}
	// -g: curl would otherwise turn [1-1000] in the address into a thousand requests.
	parts := []string{"curl -g"}
	if shell == "powershell" {
		parts = []string{"globoff"}
	}
	for _, option := range options {
		quoted, err := quote(option.value)
		if err != nil {
			return "", err
		}
		if shell == "powershell" {
			parts = append(parts, option.name+" = "+quoted)
		} else {
			parts = append(parts, option.flag+quoted)
		}
	}
	command := strings.Join(parts, next)
	if shell == "powershell" {
		// The request goes to curl as a config file: Windows PowerShell drops quotes from arguments, and on a UTF-8 console
		// starts what it pipes with a byte order mark that curl refuses. Nothing in a
		// here-string is special but a line that starts with '@, and every line here starts with an option's name.
		return "& { $f = (New-TemporaryFile).FullName; try { [IO.File]::WriteAllText($f, @'\n" + command + "\n'@); curl.exe -K $f } finally { [IO.File]::Delete($f) } }", nil
	}
	if shell == "cmd" && len(command) > 8000 {
		return "", errors.New("this request is too long for cmd; use --shell powershell")
	}
	return command, nil
}

func controlCharacter(r rune) bool { return r < 0x20 || r >= 0x7f && r < 0xa0 }

// bashQuote also serves zsh. Control characters could end a paste early, and "!" recalls history even in some quoted
// text, so both are written as escapes.
func bashQuote(value string) (string, error) {
	if strings.ContainsRune(value, 0) {
		return "", errCurlControl
	}
	if !strings.ContainsFunc(value, func(r rune) bool { return controlCharacter(r) || r == '!' }) {
		return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'", nil
	}
	var out strings.Builder
	out.WriteString("$'")
	for _, r := range value {
		switch {
		case r == '\\' || r == '\'':
			out.WriteString(`\` + string(r))
		case r == '\n':
			out.WriteString(`\n`)
		case r == '!' || controlCharacter(r):
			for _, b := range []byte(string(r)) {
				fmt.Fprintf(&out, `\x%02x`, b)
			}
		default:
			out.WriteRune(r)
		}
	}
	out.WriteString("'")
	return out.String(), nil
}

var errCurlControl = errors.New("this request has control characters a command can't carry; use replay")

// curlConfigQuote is a value in curl's own config file.
func curlConfigQuote(value string) (string, error) {
	quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`).Replace(value)
	if strings.ContainsFunc(quoted, controlCharacter) {
		return "", errCurlControl
	}
	return `"` + quoted + `"`, nil
}

// cmdQuote quotes for curl's argument parser, then escapes that for cmd. Every quote is escaped too, so cmd never thinks
// it is inside one; the escape after a % keeps %NAME% from naming a variable.
func cmdQuote(value string) (string, error) {
	if strings.ContainsFunc(value, func(r rune) bool { return r < 0x20 || r > 0x7e }) {
		return "", errors.New("cmd can't carry this request's line breaks or special characters; use --shell powershell")
	}
	var argument strings.Builder
	argument.WriteByte('"')
	backslashes := 0
	for _, r := range value + `"` {
		if r == '\\' {
			backslashes++
			continue
		}
		if r == '"' {
			backslashes *= 2
		}
		argument.WriteString(strings.Repeat(`\`, backslashes))
		backslashes = 0
		if r == '"' {
			argument.WriteByte('\\')
		}
		argument.WriteRune(r)
	}
	// The closing quote went through the loop as if it were part of the value: take its backslash off again.
	quoted := strings.TrimSuffix(argument.String(), `\"`) + `"`
	var out strings.Builder
	var last rune
	for _, r := range quoted {
		plain := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune(` _-./:,=\`, r)
		if !plain || last == '%' {
			out.WriteByte('^')
		}
		out.WriteRune(r)
		last = r
	}
	return out.String(), nil
}
