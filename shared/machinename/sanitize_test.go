package machinename

import (
	"strings"
	"testing"
)

func TestSanitizeHostAndTypedNames(t *testing.T) {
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

// The default name keeps only the host name's first label; a long macOS host name kept "-l" of ".local" (G-05).
func TestFromHostnameKeepsTheFirstLabel(t *testing.T) {
	long := "sjc20-bb714-d7aaf5ec-baae-493b-8fb5-238722e7a289-5A0ECA9C0E13"
	for in, want := range map[string]string{
		long + ".local":                  strings.ToLower(long),
		"Manageds-Virtual-Machine.local": "manageds-virtual-machine",
		" macmini.lan ":                  "macmini",
		"Zoë's_Build.local":              "zoes-build",
		"build-7.corp.example.com.":      "build-7",
		"DESKTOP-AB12CD":                 "desktop-ab12cd",
		"rcp-l":                          "rcp-l",
		".local":                         "local",
		"":                               Fallback,
		strings.Repeat("a", 70) + ".lan": strings.Repeat("a", 63),
	} {
		got := FromHostname(in)
		if got != want {
			t.Errorf("FromHostname(%q) = %q, want %q", in, got, want)
		}
		if Validate(got) != nil {
			t.Errorf("FromHostname(%q) = %q is not a valid name", in, got)
		}
	}
}
