package machinename

import (
	"strings"
	"testing"
)

func TestSanitizeLikeTailscale(t *testing.T) {
	for in, want := range map[string]string{
		"Zoë's_Build.local":       "zoes-build-local",
		"My MacBook Pro":          "my-macbook-pro",
		"host_01":                 "host-01",
		"--Weird__Name--":         "weird-name",
		"Straße":                  "strasse",
		"東京":                      Fallback,
		"":                        Fallback,
		"  ":                      Fallback,
		"zoe-build":               "zoe-build",
		"DESKTOP-AB12CD":          "desktop-ab12cd",
		"a..b":                    "a-b",
		"café-server.lan":         "cafe-server-lan",
		strings.Repeat("a", 70):   strings.Repeat("a", 63),
		strings.Repeat("ab-", 30): strings.TrimRight(strings.Repeat("ab-", 21), "-"),
	} {
		got := Sanitize(in)
		if got != want {
			t.Errorf("Sanitize(%q) = %q, want %q", in, got, want)
		}
		if Validate(got) != nil {
			t.Errorf("Sanitize(%q) = %q is not a valid name", in, got)
		}
	}
}
