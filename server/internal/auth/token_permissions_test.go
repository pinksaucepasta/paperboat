package auth

import "testing"

func TestParseTokenPermissions(t *testing.T) {
	p, err := ParseTokenPermissions([]byte(`{"machines":"read","env":"change","logs":"read"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		area         string
		read, change bool
	}{{"machines", true, false}, {"env", true, true}, {"logs", true, false}, {"members", false, false}, {"", false, false}} {
		if p.Allow(c.area, false) != c.read || p.Allow(c.area, true) != c.change {
			t.Errorf("%q: read %v, change %v", c.area, p.Allow(c.area, false), p.Allow(c.area, true))
		}
	}
	for _, none := range []string{"", "null"} {
		if p, err := ParseTokenPermissions([]byte(none)); err != nil || p != nil {
			t.Errorf("%q = %v, %v", none, p, err)
		}
	}
	for _, bad := range []string{`[]`, `"read"`, `{"billing":"read"}`, `{"machines":"write"}`, `{"machines":""}`, `{"machines":true}`, `{"logs":"change"}`} {
		if p, err := ParseTokenPermissions([]byte(bad)); err == nil {
			t.Errorf("%s = %v", bad, p)
		}
	}
}
