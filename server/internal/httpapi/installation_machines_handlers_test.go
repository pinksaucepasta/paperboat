package httpapi

import (
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/installation"
)

func TestTheDNSProviderShowsItsName(t *testing.T) {
	settings := []installation.ShownSetting{{Name: "PAPERBOAT_DNS_PROVIDER", Value: "cloudflare"}, {Name: "PAPERBOAT_REGION_NAME", Value: "cloudflare"}, {Name: "PAPERBOAT_DNS_PROVIDER", Value: "acme"}}
	nameDNSProvider(settings)
	values := []string{settings[0].Value, settings[1].Value, settings[2].Value}
	if !slices.Equal(values, []string{"Cloudflare", "cloudflare", "acme"}) {
		t.Fatalf("shown as %q", values)
	}
}
