package machineguard

import (
	"strings"
	"testing"
)

// The system's PAC decides for every user's programs: only what hostd writes gets in.
func TestSystemPACTakesOnlyOurOwnText(t *testing.T) {
	const head = "function FindProxyForURL(url, host) {\n  host = host.toLowerCase().replace(/\\.$/, '').replace(/^\\[|\\]$/g, '');\n  var proxy = \"PROXY 127.0.0.1:17400\";\n"
	const tail = "  return 'DIRECT';\n}\n"
	if got := SystemPAC([]string{head + "  return proxy;\n" + tail}); strings.Contains(got, "17400") || !strings.Contains(got, "return 'PROXY "+systemProxyAddress) {
		t.Fatalf("our own: %s", got)
	}
	for _, body := range []string{
		userPAC,
		strings.Replace(head, "127.0.0.1", "192.0.2.1", 1) + "  return proxy;\n" + tail,
		head + "  return 'PROXY 127.0.0.1:9';\n" + tail,
		head + "  if (host === \"a\"+eval(\"1\")) return \"PROXY 127.0.0.1:9\";\n" + tail,
		head + "  return proxy;\n" + tail + "function isInNet() { return 1; }\n",
		head + "  return proxy;\n  return 'DIRECT';\n",
	} {
		if got := SystemPAC([]string{body}); got != directPAC {
			t.Fatalf("taken: %s\ngives: %s", body, got)
		}
	}
}
