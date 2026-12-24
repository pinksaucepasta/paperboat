package installline

import "testing"

func TestOnlyPlainValuesStandInAnInstallLine(t *testing.T) {
	for _, good := range []string{"https://get.example.test", "https://get.example.test/", "https://api.example.test:8443", "https://[2001:db8::1]:8443",
		"https://[::1]", "https://203.0.113.10:443", "https://example.test/paperboat/get", "http://127.0.0.1:8080"} {
		if !Address(good) {
			t.Errorf("%q was refused", good)
		}
	}
	for _, bad := range []string{"", "https://", "x", "file:///x", "https://a.test/$(id)", "https://a.test/`id`", "https://a.test;id", "https://a.test/;id", "https://a.test/a|b",
		"https://a.test/a b", "https://a.test/'", "https://a.test\u2019;id", "https://a.test/\u2018x\u2019", "https://a.test\n", "https://a.test/a&b", "https://u@a.test", "https://a.test?x=1",
		"https://a.test/#f", "https://a.test//b", "https://[::1", "https://a.test/%24"} {
		if Address(bad) {
			t.Errorf("%q was accepted", bad)
		}
	}
	if !Token("pbj_aZ09-_.x") {
		t.Error("a token was refused")
	}
	for _, bad := range []string{"", "a b", "a'b", "a\u2019b", "a;b", "$(id)", "a\n"} {
		if Token(bad) {
			t.Errorf("token %q was accepted", bad)
		}
	}
}
