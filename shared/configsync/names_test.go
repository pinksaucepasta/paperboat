package configsync

import "testing"

func TestNamed(t *testing.T) {
	names := []string{"me/dotfiles", "acme/config", "config", "other/dotfiles", "Team"}
	for _, c := range []struct {
		name    string
		at      int
		several bool
	}{
		{"acme/config", 1, false}, {"config", 2, false}, {"dotfiles", 0, true}, {"other/dotfiles", 3, false}, {"team", 4, false}, {"none", -1, false}, {"", -1, false}, {"acme", -1, false},
	} {
		if at, several := Named(c.name, names); at != c.at || several != c.several {
			t.Errorf("%q: %d %v", c.name, at, several)
		}
	}
}
