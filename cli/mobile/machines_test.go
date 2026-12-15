package mobile

import "testing"

// A machine's previews and tunnels open in the browser only as https URLs (console urlOf): a bare host gets https, and
// any other scheme or a URL with credentials is dropped rather than handed to Android.
func TestPublicURLOpensOnlyHTTPS(t *testing.T) {
	for endpoint, want := range map[string]string{
		"app-1.preview.example.test":         "https://app-1.preview.example.test",
		"https://tun.example.test/path":      "https://tun.example.test/path",
		"  https://tun.example.test  ":       "https://tun.example.test",
		"http://tun.example.test":            "",
		"javascript:alert(1)":                "",
		"intent://x#Intent;end":              "",
		"https://user:pass@tun.example.test": "",
		"":                                   "",
	} {
		if got := publicURL(endpoint); got != want {
			t.Errorf("publicURL(%q) = %q; want %q", endpoint, got, want)
		}
	}
	if _, err := testCore(t).Call("machines.links", `{"machineId":""}`); err == nil {
		t.Fatal("links without a machine were listed")
	}
}
