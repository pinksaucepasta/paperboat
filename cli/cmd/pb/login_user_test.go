package main

import (
	"testing"
)

func TestAdminCommandsStayRoot(t *testing.T) {
	t.Setenv("PB_RECIPE", "")
	for _, c := range []struct {
		args []string
		root bool
	}{
		{[]string{"install"}, true},
		{[]string{"uninstall"}, true},
		{[]string{"update"}, true},
		{[]string{"daemon"}, true},
		{[]string{"service", "start"}, true},
		{[]string{"pair", "pbr_abc"}, true},
		{[]string{"pair"}, false},
		{[]string{"auth", "status"}, false},
		{[]string{"doctor"}, false},
		{[]string{"ls"}, false},
		{[]string{"reset"}, false},
		{[]string{}, false},
	} {
		if got := staysRoot(c.args); got != c.root {
			t.Errorf("staysRoot(%q) = %v, want %v", c.args, got, c.root)
		}
	}
	t.Setenv("PB_RECIPE", "pbr_abc")
	if !staysRoot([]string{"pair"}) {
		t.Error("pair with PB_RECIPE=pbr_… does not stay root")
	}
}
