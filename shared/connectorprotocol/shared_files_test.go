package connectorprotocol

import (
	"fmt"
	"strings"
	"testing"
)

func TestSharedTooLarge(t *testing.T) {
	if got := SharedTooLarge(2 << 20); got != "Up to 2 MB can be shared as one link. Send more with pb send." {
		t.Error(got)
	}
}

func TestSharedFileIDs(t *testing.T) {
	ids := make([]string, MaxSharedFiles+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("%016x", i)
	}
	for _, address := range []string{ids[1], strings.Join(ids[:2], ","), strings.Join(ids[:MaxSharedFiles], ",")} {
		if got := SharedFileIDs(address); strings.Join(got, ",") != address || !ValidOriginAddressSize("file", address) {
			t.Errorf("%d bytes: %d ids", len(address), len(got))
		}
	}
	for _, address := range []string{"", ",", ids[1] + ",", ids[1] + "," + ids[1], ids[1] + ", " + ids[2], strings.ToUpper("abcdefabcdefabcd"), "../../etc/passwd", strings.Join(ids, ",")} {
		if SharedFileIDs(address) != nil || ValidOriginAddressSize("file", address) {
			t.Errorf("%.40q accepted", address)
		}
	}
	if ValidOriginAddressSize("unix", "/"+strings.Repeat("a", MaxOriginAddressBytes)) || !ValidOriginAddressSize("http", "127.0.0.1:80") {
		t.Error("other origins keep their limit")
	}
}
