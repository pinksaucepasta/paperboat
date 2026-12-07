//go:build darwin || linux

package hostinstall

import "testing"

func TestOperatorMarkerBodyHoldsOnlyAccountAndUID(t *testing.T) {
	body, err := operatorMarkerBody("alice", 1001)
	if err != nil || string(body) != `{"account":"alice","uid":1001}` {
		t.Fatalf("body=%s err=%v", body, err)
	}
	for _, bad := range []struct {
		account string
		uid     int
	}{{"", 1}, {"a", -1}} {
		if _, err := operatorMarkerBody(bad.account, bad.uid); err == nil {
			t.Fatalf("%+v accepted", bad)
		}
	}
}
