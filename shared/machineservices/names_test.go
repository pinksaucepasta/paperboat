package machineservices

import (
	"strings"
	"testing"
)

func TestShownName(t *testing.T) {
	for want, n := range map[string]Neighbor{
		"Living Room TV":     {Names: []string{"Living Room TV", "android-tv"}, Model: "BRAVIA", Vendor: "Sony"},
		"Brother HL-L2350DW": {Model: "Brother HL-L2350DW", Vendor: "Brother", Kind: KindPrinter},
		"TP-Link router":     {Vendor: "TP-Link", Kind: KindRouter},
		"Samsung TV":         {Vendor: "Samsung", Kind: KindTV},
		"Xiaomi device":      {Vendor: "Xiaomi"},
		"Router":             {Kind: KindRouter, MAC: "da:a1:19:00:00:01"},
		"TV":                 {Kind: KindTV},
		"Phone or laptop":    {MAC: "da:a1:19:00:00:01"},
		"Network device":     {MAC: "02:42:ac:11:00:02"},
	} {
		if got := ShownName(n); got != want {
			t.Errorf("%+v is shown as %q, want %q", n, got, want)
		}
	}
	if got := ShownName(Neighbor{}); got != "Network device" {
		t.Errorf("nothing known: %q", got)
	}
}

func TestTidyName(t *testing.T) {
	for in, want := range map[string]string{
		" Living\u00a0room\n TV ": "Living room TV", "a\u202eb\x00c\xff": "ab c", "\u200b\u2066": "", "Küche 📺": "Küche 📺",
		strings.Repeat("é", 500): strings.Repeat("é", maxShownName),
	} {
		if got := TidyName(in); got != want || got != "" && !NameHint(got) {
			t.Errorf("TidyName(%q) = %q, want %q", in, got, want)
		}
	}
}

// A sleeping device keeps its name; a new one at its address does not get it.
func TestKeepNamesFollowsTheMAC(t *testing.T) {
	const a, b, router = "3c:5a:b4:00:00:01", "3c:5a:b4:00:00:02", "3c:5a:b4:00:00:09"
	earlier := []Neighbor{{IP: "10.0.0.5", MAC: a, Names: []string{"tv"}}, {IP: "10.0.0.6", Names: []string{"no mac"}},
		{IP: "10.0.0.7", MAC: router, Names: []string{"far"}}, {IP: "10.0.0.8", MAC: router}, {IP: "10.0.0.9", MAC: b, Model: "X1"}}
	items := []Neighbor{{IP: "10.0.0.5", MAC: b}, {IP: "10.0.0.20", MAC: a}, {IP: "fd00::5", MAC: a}, {IP: "10.0.0.6"},
		{IP: "10.0.0.7", MAC: router}, {IP: "10.0.0.8", MAC: router}}
	KeepNames(items, earlier)
	for i, want := range []string{"X1", "tv", "tv", "", "far", ""} {
		if got := KnownName(items[i]); got != want {
			t.Errorf("%s is %q, want %q", items[i].IP, got, want)
		}
	}
}
