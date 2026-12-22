package accessrules

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestNormalizeMasksDedupesAndBounds(t *testing.T) {
	got, err := Normalize(Rules{Allow: []string{" 10.1.2.3/8 ", "10.0.0.0/8", "::ffff:192.0.2.1", "2001:db8::5/48"}, Deny: nil})
	if err != nil || strings.Join(got.Allow, ",") != "10.0.0.0/8,192.0.2.1/32,2001:db8::/48" || got.Deny == nil || len(got.Deny) != 0 {
		t.Fatalf("normalized = %+v %v", got, err)
	}
	for name, bad := range map[string]Rules{
		"text":        {Allow: []string{"office"}},
		"allow /0 v4": {Allow: []string{"0.0.0.0/0"}}, "allow /0 v6": {Allow: []string{"::/0"}}, "zone": {Deny: []string{"fe80::1%eth0"}},
		"too many": {Allow: func() []string {
			out := make([]string, MaxEntries()+1)
			for i := range out {
				out[i] = fmt.Sprintf("10.0.%d.%d", i/256, i%256)
			}
			return out
		}()},
	} {
		if _, err := Normalize(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
}

func TestNormalizeKeepsDenyOfAWholeFamily(t *testing.T) {
	got, err := Normalize(Rules{Deny: []string{"0.0.0.0/0", "::/0"}})
	if err != nil || strings.Join(got.Deny, ",") != "0.0.0.0/0,::/0" {
		t.Fatalf("deny /0 = %+v %v", got, err)
	}
}

func TestNotesSayWhatOneFamilyListsMiss(t *testing.T) {
	const v4, v6 = "192.0.2.0/24", "2001:db8::/64"
	for _, tc := range []struct {
		allow, deny []string
		want        string
	}{
		{nil, nil, ""},
		{[]string{v4, v6}, []string{v4, v6}, ""},
		{[]string{v4}, nil, "Visitors who arrive over IPv6 are refused."},
		{[]string{v6}, nil, "Visitors who arrive over IPv4 are refused."},
		{nil, []string{v4}, "The deny list does not stop the same visitor over IPv6."},
		{nil, []string{v6}, "The deny list does not stop the same visitor over IPv4."},
		{[]string{v4}, []string{v4}, "Visitors who arrive over IPv6 are refused."},
		{[]string{v4, v6}, []string{v4}, "The deny list does not stop the same visitor over IPv6."},
	} {
		if got := strings.Join((Rules{Allow: tc.allow, Deny: tc.deny}).Notes(), "|"); got != tc.want {
			t.Errorf("allow %v deny %v: %q, want %q", tc.allow, tc.deny, got, tc.want)
		}
	}
}
