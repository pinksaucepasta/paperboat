package flowlog

import "testing"

// A server refusal's consumer is the one consumer of its capability; a capability with none, or with two
// (private_access), stays unknown.
func TestServerConsumer(t *testing.T) {
	for capability, want := range map[string]string{"terminal": "terminal", "exec": "exec", "managed_ssh": "ssh", "files": "file_transfer",
		"inspector": "inspector", "recording": "recording", "config_compare": "config_compare", "private_access": "unknown", "preview_manage": "unknown", "": "unknown"} {
		if got := serverConsumer(capability); got != want {
			t.Errorf("serverConsumer(%q) = %q, want %q", capability, got, want)
		}
	}
}
