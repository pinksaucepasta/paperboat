package networkmonitor

import (
	"strings"
	"testing"
)

func TestInterfaceListRefusesWhatItCannotRead(t *testing.T) {
	for _, raw := range []string{"not json", `{"name":"wlan0"}`, "[" + strings.Repeat(" ", maxInterfaceList) + "]"} {
		if _, err := parseInterfaceList([]byte(raw)); err == nil {
			t.Errorf("%.20q: read as a list; a broken list must fail, not read as no interfaces", raw)
		}
	}
	list, err := parseInterfaceList([]byte(`[{"name":"wlan0","up":true,"addrs":[{"ip":"192.0.2.50","prefixLen":99}]},{"name":""}]`))
	if err != nil || len(list) != 1 || list[0].Name != "wlan0" || len(list[0].AltAddrs) != 1 || list[0].AltAddrs[0].String() != "192.0.2.50" {
		t.Fatalf("got %+v, %v; want wlan0 with its address kept (bad prefix dropped) and the unnamed entry left out", list, err)
	}
}
