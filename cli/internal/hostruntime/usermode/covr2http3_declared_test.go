//go:build !windows

package usermode

import (
	"os"
	"testing"
)

// Declared reports presence of Env with any value (including "" and "0"),
// unlike ForegroundChild/Enabled which require "1"; euid does not gate it.
func TestCovR2Http3DeclaredReportsPresenceNotValue(t *testing.T) {
	old := euid
	t.Cleanup(func() { euid = old })

	cases := []struct {
		name  string
		set   bool
		value string
		euid  int
		want  bool
	}{
		{"absent non-root", false, "", 1000, false},
		{"absent root", false, "", 0, false},
		{"empty value non-root", true, "", 1000, true},
		{"empty value root", true, "", 0, true},
		{"zero value non-root", true, "0", 1000, true},
		{"zero value root", true, "0", 0, true},
		{"one value root", true, "1", 0, true},
		{"any other value", true, "anything", 1000, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			euid = func() int { return tc.euid }
			if tc.set {
				t.Setenv(Env, tc.value)
			} else {
				oldValue, had := os.LookupEnv(Env)
				if err := os.Unsetenv(Env); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if had {
						_ = os.Setenv(Env, oldValue)
					} else {
						_ = os.Unsetenv(Env)
					}
				})
				if _, present := os.LookupEnv(Env); present {
					t.Fatalf("test setup: %s still present after unset", Env)
				}
			}
			if got := Declared(); got != tc.want {
				t.Fatalf("Declared() = %t; want %t", got, tc.want)
			}
		})
	}
}
