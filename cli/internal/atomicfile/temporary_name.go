package atomicfile

import "strings"

// IsTemporaryFor reports whether file is a temporary Write leaves (only when interrupted) beside destination
// <name> on this OS. Matching both forms keeps a store copied between systems clean too.
func IsTemporaryFor(name, file string) bool {
	if digits, ok := strings.CutPrefix(file, "."+name); ok && digits != "" && allIn(digits, "0123456789") {
		return true
	}
	if hex, ok := strings.CutPrefix(file, ".paperboat-"); ok && len(hex) == 32 && allIn(hex, "0123456789abcdef") {
		return true
	}
	return false
}

func allIn(value, alphabet string) bool {
	for _, r := range value {
		if !strings.ContainsRune(alphabet, r) {
			return false
		}
	}
	return true
}
