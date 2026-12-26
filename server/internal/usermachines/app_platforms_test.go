package usermachines

import (
	"strings"
	"testing"
)

func TestAppPlatformFilterCoversCurrentAndPlannedOperatingSystems(t *testing.T) {
	want := "android,ios,ipados,tvos"
	if got := inventoryPlatformFilter("app"); got != want {
		t.Fatalf("app filter = %q, want %q", got, want)
	}
	for _, platform := range strings.Split(want, ",") {
		if !isAppPlatform(platform) {
			t.Errorf("%q is not an app platform", platform)
		}
	}
	if isAppPlatform("linux") {
		t.Fatal("Linux is an app platform")
	}
}
