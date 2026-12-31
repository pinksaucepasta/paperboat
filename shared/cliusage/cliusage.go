// Package cliusage builds the public sentence for a mistyped invocation,
// shared wording for pb and pbh: an unknown flag, a flag missing its value
// or holding an invalid one (the flag's name only, never the value), or an
// unknown subcommand word of a command group. A word that could be a pasted
// secret is never echoed.
package cliusage

import (
	"fmt"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

var (
	unknownFlag      = lazyre.New(`^unknown flag: --([a-z][a-z0-9-]{0,39})$`)
	unknownShorthand = lazyre.New(`^unknown shorthand flag: '([A-Za-z0-9])' in -`)
	needsValue       = lazyre.New(`^flag needs an argument: (?:(--[A-Za-z0-9][A-Za-z0-9_-]*)|'([A-Za-z0-9])' in -)`)
	invalidValue     = lazyre.New(`^invalid argument ".*" for "(?:-[A-Za-z0-9], )?(--[A-Za-z0-9][A-Za-z0-9_-]*)" flag`)
	// A subcommand or flag name is a short lowercase word: tokens (pbat_…),
	// keys and mixed-case or long values never match.
	unknownCommand = lazyre.New(`^unknown command "([a-z][a-z0-9-]{0,23})" for "`)
)

// subcommandLike reports whether word can be echoed as a mistyped subcommand
// or flag name: also at most 5 digits, so a short numeric or hex secret
// pasted there is not.
func subcommandLike(word string) bool {
	digits := 0
	for _, r := range word {
		if r >= '0' && r <= '9' {
			digits++
		}
	}
	return digits <= 5
}

// Message returns the public sentence for err against the command at path,
// or false when err is none of the mistyped-invocation shapes above (the
// caller then uses its generic invalid-arguments sentence). hasSubcommands
// says whether the command lists subcommands, for the unknown-command case.
func Message(path string, hasSubcommands bool, err error) (string, bool) {
	if err == nil {
		return "", false
	}
	help := fmt.Sprintf("Run `%s --help` to list them.", path)
	first, _, _ := strings.Cut(err.Error(), "\n")
	var message string
	if match := unknownFlag.FindStringSubmatch(first); match != nil && subcommandLike(match[1]) {
		message = fmt.Sprintf("--%s is not a flag of %s. %s", match[1], path, help)
	} else if match := unknownShorthand.FindStringSubmatch(first); match != nil {
		message = fmt.Sprintf("-%s is not a flag of %s. %s", match[1], path, help)
	} else if match := needsValue.FindStringSubmatch(first); match != nil {
		flag := match[1]
		if flag == "" {
			flag = "-" + match[2]
		}
		message = fmt.Sprintf("%s needs a value. Run `%s --help` for its form.", flag, path)
	} else if match := invalidValue.FindStringSubmatch(first); match != nil {
		message = fmt.Sprintf("The value of %s is not valid. Run `%s --help` for its form.", match[1], path)
	} else if match := unknownCommand.FindStringSubmatch(first); match != nil && hasSubcommands && subcommandLike(match[1]) {
		message = fmt.Sprintf("%s is not a command of %s. Run `%s --help` to list them.", match[1], path, path)
	}
	return message, message != ""
}
