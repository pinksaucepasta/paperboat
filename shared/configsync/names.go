package configsync

import (
	"slices"
	"strings"
)

// Named finds the repository a file means by name: the whole name first ("acme/config"), else the part after the owner
// ("config"), in any case. It is -1 when none has the name, and several is true when more than one does.
func Named(name string, names []string) (at int, several bool) {
	for _, same := range []func(string) bool{
		func(n string) bool { return strings.EqualFold(n, name) },
		func(n string) bool {
			_, short, _ := strings.Cut(n, "/")
			return short != "" && strings.EqualFold(short, name)
		},
	} {
		if at = slices.IndexFunc(names, same); at >= 0 {
			return at, slices.IndexFunc(names[at+1:], same) >= 0
		}
	}
	return -1, false
}
