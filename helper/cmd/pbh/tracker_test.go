package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

func TestTrackerQuestion(t *testing.T) {
	file, _ := settings.Parse("PAPERBOAT_PARTS=server,storage,tracker\nPAPERBOAT_DOMAIN=boat.example.com\n")
	ask := func(given ...[2]string) {
		t.Helper()
		if err := (&answers{t: t, given: given}).asker().tracker(t.Context(), file); err != nil {
			t.Fatal(err)
		}
	}
	if got := trackerHost(file); got != "errors.boat.example.com" {
		t.Error(got)
	}
	ask([2]string{"Where should errors", "elsewhere"}, [2]string{"What is your error tracker's DSN", "https://key@tracker.example.net/7"})
	if trackerIn(file) || file.Get(sentryDSN) != "https://key@tracker.example.net/7" || shownTracker(file) != "tracker.example.net" {
		t.Error(file.Text(), shownTracker(file))
	}
	ask([2]string{"Where should errors", "here"})
	if !trackerIn(file) || ownTracker(file) {
		t.Error(file.Text())
	}
	ask([2]string{"Where should errors", "none"})
	if trackerIn(file) || ownTracker(file) || shownTracker(file) != "none" {
		t.Error(file.Text())
	}
	for _, bad := range []string{"", "tracker.example.net", "http://key@tracker.example.net/7", "https://tracker.example.net/7", "https://key@tracker.example.net"} {
		if validDSN(bad) == nil {
			t.Errorf("taken: %q", bad)
		}
	}
	for host, good := range map[string]bool{"errors.boat.example.com": true, "bugs.boat.example.com": true, "app.boat.example.com": false, "a.b.boat.example.com": false, "errors.example.net": false} {
		if err := validTrackerHost(host, "boat.example.com"); (err == nil) != good {
			t.Error(host, err)
		}
	}
}

func TestAddTracker(t *testing.T) {
	before, elsewhere := installTracker, trackerElsewhere
	t.Cleanup(func() { installTracker, trackerElsewhere = before, elsewhere })
	installTracker = func(context.Context, string) (string, error) {
		return "postgres://glitchtip:pw@127.0.0.1:5432/glitchtip", nil
	}
	dir := t.TempDir()
	c := containers.ServerConfig{Domain: "boat.example.com", Tracker: "errors.boat.example.com"}
	file, _ := settings.Parse("PAPERBOAT_PARTS=server,database,tracker\nPAPERBOAT_DOMAIN=boat.example.com\n")
	extra := map[string]string{}
	if _, err := addTracker(t.Context(), dir, c, file, false, "", nil, extra); err != nil || len(extra) == 0 {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Error("a check wrote something")
	}
	keys, err := addTracker(t.Context(), dir, c, file, true, "postgres://paperboat:pw@127.0.0.1:5432/paperboat", nil, extra)
	if err != nil || extra[sentryDSN] != keys.DSN(c.Tracker, "server") {
		t.Fatal(err, extra)
	}
	pages, err := pageTrackers(file, c.Tracker, keys)
	if err != nil || pages[installation.ConsoleSentryDSN] == pages[installation.AdminSentryDSN] || !strings.HasSuffix(pages[installation.AdminSentryDSN], "@errors.boat.example.com/3") {
		t.Error(pages, err)
	}
	both, _ := settings.Parse(file.Text() + "PAPERBOAT_SENTRY_DSN=https://key@tracker.example.net/7\n")
	if _, err := addTracker(t.Context(), dir, c, both, true, "", nil, extra); err == nil || !strings.Contains(err.Error(), "take one of them out") {
		t.Error("two trackers:", err)
	}
	own, _ := settings.Parse("PAPERBOAT_SENTRY_DSN=https://key@tracker.example.net/7\n")
	if pages, err := pageTrackers(own, "", nil); err != nil || pages[installation.ConsoleSentryDSN] != "https://key@tracker.example.net/7" {
		t.Error("the owner's own tracker does not cover the pages", pages, err)
	}
}
