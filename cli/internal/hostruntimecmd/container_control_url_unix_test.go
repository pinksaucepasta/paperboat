//go:build linux || darwin

package hostruntimecmd

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
)

// Restored from main (foreground_linux_test.go): a container start without PAPERBOAT_CONTROL_URL uses the build's
// server, like a normal install, and every control URL is validated before it is recorded.
func TestForegroundFromEnvDefaultsToTheBuildsServerAndValidates(t *testing.T) {
	t.Cleanup(func(old string) func() { return func() { buildinfo.DefaultServerURL = old } }(buildinfo.DefaultServerURL))
	buildinfo.DefaultServerURL = " https://control.example.test/ "
	environ := func(values map[string]string) func(string) string {
		return func(key string) string { return values[key] }
	}
	if got, err := containerControlURL(environ(nil)); err != nil || got != "https://control.example.test" {
		t.Fatalf("default = %q, %v", got, err)
	}
	if got, err := containerControlURL(environ(map[string]string{ControlURLEnv: " https://own.example.test/ "})); err != nil || got != "https://own.example.test" {
		t.Fatalf("PAPERBOAT_CONTROL_URL = %q, %v", got, err)
	}
	for name, value := range map[string]string{
		"http control": "http://control.example.test",
		"query":        "https://control.example.test/?x=1",
		"fragment":     "https://control.example.test/#x",
		"credentials":  "https://user:secret@control.example.test",
		"no host":      "https:///path",
	} {
		if _, err := containerControlURL(environ(map[string]string{ControlURLEnv: value})); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
	buildinfo.DefaultServerURL = ""
	if _, err := containerControlURL(environ(nil)); err == nil {
		t.Fatal("a build with no default server and no PAPERBOAT_CONTROL_URL was accepted")
	}
}
