package publicationdns

import "testing"

func TestTargetAndRecordType(t *testing.T) {
	target, err := Target("https://stable.example.test")
	if err != nil || target != "stable.example.test" {
		t.Fatalf("Target = %q, %v", target, err)
	}
	for _, c := range []struct{ host, provider, wantType string }{
		{"www.example.com", "generic", "CNAME"},
		{"*.example.com", "generic", "CNAME"},
		{"example.com", "route53", "ALIAS"},
		{"example.com", "cloudflare", "CNAME"},
		{"example.com", "generic", "ANAME"},
	} {
		if got := DomainRecordType(c.host, c.provider); got != c.wantType {
			t.Fatalf("DomainRecordType(%q, %q) = %q, want %q", c.host, c.provider, got, c.wantType)
		}
	}
}
