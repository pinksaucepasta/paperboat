package edgelimits

import (
	"encoding/json"
	"testing"
)

func TestDefaultLimitsAreValidAndKeepOneStreamAbove150Mbps(t *testing.T) {
	d := Default()
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	if bits := d.Publication.BytesPerSecond * 8; bits < 150_000_000 {
		t.Fatalf("publication byte rate %d bit/s is below PR-06's 150 Mbit/s", bits)
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"publication":{"bytes_per_second":25165824,"byte_burst":1048576},"account":{"bytes_per_second":33554432,"byte_burst":1048576},"max_request_bytes":2000000000}`
	if string(raw) != want {
		t.Fatalf("wire = %s", raw)
	}
	for name, bad := range map[string]func(*IngressLimits){
		"zero byte rate":          func(l *IngressLimits) { l.Publication.BytesPerSecond = 0 },
		"negative request size":   func(l *IngressLimits) { l.MaxRequestBytes = -1 },
		"tiny byte burst":         func(l *IngressLimits) { l.Account.ByteBurst = 1024 },
		"account below its route": func(l *IngressLimits) { l.Account.BytesPerSecond = l.Publication.BytesPerSecond - 1 },
	} {
		l := Default()
		bad(&l)
		if l.Validate() == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

// The zero set is the no-limit answer a customer-owned edge gets; half of it is still a mistake.
func TestZeroLimitsMeanNoLimitsAndHalfZeroIsInvalid(t *testing.T) {
	if err := (IngressLimits{}).Validate(); err != nil {
		t.Fatalf("zero set: %v", err)
	}
	half := Default()
	half.Account = Limit{}
	if half.Validate() == nil {
		t.Fatal("account limit zero with a publication limit accepted")
	}
}
