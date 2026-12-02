package legalconsent

import (
	"strings"
	"testing"
)

// The Refund Policy promises these terms; the wording must keep saying them.
func TestTextKeepsThePublishedPromises(t *testing.T) {
	for _, want := range []string{
		"renews automatically", "payments are not refunded except where the law requires it", "Refund Policy",
		"start during the 14-day withdrawal period", "if I withdraw, I pay for the service up to that point",
	} {
		if !strings.Contains(Text, want) {
			t.Errorf("consent text lost %q", want)
		}
	}
	if Version == "" || len(TextSHA256()) != 64 {
		t.Fatal("version and digest are required")
	}
}
