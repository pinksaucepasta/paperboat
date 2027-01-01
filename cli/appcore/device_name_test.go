//go:build linux

package appcore

import (
	"errors"
	"strings"
	"testing"
)

// The name a person types at sign-in is the device's name; blank keeps the model name the app started with; a name
// the server would refuse is refused here, before a sign-in code is fetched.
func TestSignInDeviceName(t *testing.T) {
	c := testCore(t)
	for _, test := range []struct {
		name string
		args arguments
		want string
		bad  bool
	}{
		{"model name when nothing is typed", nil, "Test device", false},
		{"blank is nothing typed", arguments{"deviceName": "   "}, "Test device", false},
		{"typed name, trimmed, kept as typed", arguments{"deviceName": "  Anvit's Pixel 6a "}, "Anvit's Pixel 6a", false},
		{"too long", arguments{"deviceName": strings.Repeat("x", maxDeviceName+1)}, "", true},
		{"line break", arguments{"deviceName": "two\nlines"}, "", true},
	} {
		got, err := c.deviceNameFrom(test.args)
		var u *userError
		if test.bad != errors.As(err, &u) || got != test.want {
			t.Errorf("%s: got %q, %v; want %q (refused: %v)", test.name, got, err, test.want, test.bad)
		}
	}
}
