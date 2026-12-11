package rootupdate

import (
	"strings"
	"testing"
)

func TestCovRootUpCSetChannelOnlyStableAccepted(t *testing.T) {
	if err := SetChannel("stable"); err != nil {
		t.Fatalf("SetChannel(%q) = %v, want nil", "stable", err)
	}
	for _, channel := range []string{"beta", "dev", "", "STABLE", "Stable", "stable ", " stable", "https://example.test/evil"} {
		err := SetChannel(channel)
		if err == nil {
			t.Errorf("SetChannel(%q) accepted, want refusal", channel)
			continue
		}
		if !strings.Contains(err.Error(), "unknown update channel") {
			t.Errorf("SetChannel(%q) error = %q, want it to name the unknown channel", channel, err)
		}
		if !strings.Contains(err.Error(), "only stable is published") {
			t.Errorf("SetChannel(%q) error = %q, want it to say only stable is published", channel, err)
		}
		if channel != "" && !strings.Contains(err.Error(), channel) {
			t.Errorf("SetChannel(%q) error = %q, want it to quote the refused channel", channel, err)
		}
	}
}
