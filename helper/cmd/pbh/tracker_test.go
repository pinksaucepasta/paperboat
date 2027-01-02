package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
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
	for host, good := range map[string]bool{"errors.boat.example.com": true, "bugs.boat.example.com": true, "a.b.boat.example.com": true, "errors.example.net": true,
		"app.boat.example.com": false, "bugs.tunnel.boat.example.com": false, "errors": false, "https://errors.example.net": false} {
		if err := validTrackerHost(host, file); (err == nil) != good {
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
	if _, err := addTracker(t.Context(), dir, c, file, nil, false, "", extra); err != nil || len(extra) == 0 {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Error("a check wrote something")
	}
	keys, err := addTracker(t.Context(), dir, c, file, nil, true, "postgres://paperboat:pw@127.0.0.1:5432/paperboat", extra)
	if err != nil || extra[sentryDSN] != keys.DSN(c.Tracker, "server") {
		t.Fatal(err, extra)
	}
	pages, err := pageTrackers(file, c.Tracker, keys)
	if err != nil || pages[installation.ConsoleSentryDSN] == pages[installation.AdminSentryDSN] || !strings.HasSuffix(pages[installation.AdminSentryDSN], "@errors.boat.example.com/3") {
		t.Error(pages, err)
	}
	if _, err := addTracker(t.Context(), dir, c, file, nil, true, "", extra); err != nil {
		t.Fatal(err)
	}
	if again, err := containers.LoadTrackerKeys(dir, false); err != nil || again.Token != keys.Token || again.Secret != keys.Secret {
		t.Error("applying again signs the owner out of the tracker", err)
	}
	both, _ := settings.Parse(file.Text() + "PAPERBOAT_SENTRY_DSN=https://key@tracker.example.net/7\n")
	if _, err := addTracker(t.Context(), dir, c, both, nil, true, "", extra); err == nil || !strings.Contains(err.Error(), "take one of them out") {
		t.Error("two trackers:", err)
	}
	own, _ := settings.Parse("PAPERBOAT_SENTRY_DSN=https://key@tracker.example.net/7\n")
	if pages, err := pageTrackers(own, "", nil); err != nil || pages[installation.ConsoleSentryDSN] != "https://key@tracker.example.net/7" {
		t.Error("the owner's own tracker does not cover the pages", pages, err)
	}
}

// The tracker on another machine: the server reports there by its public name, and that machine finds what it needs; without it nothing is left.
func TestAddTrackerElsewhere(t *testing.T) {
	dir := t.TempDir()
	file, _ := settings.Parse("PAPERBOAT_PARTS=server,database\nPAPERBOAT_DOMAIN=boat.example.com\n")
	c := containers.ServerConfig{Domain: "boat.example.com", Email: "ops@example.com"}
	if err := containers.SaveTrackerMachine(dir, &installation.TrackerMachine{ID: "m1", Address: "203.0.113.7"}); err != nil {
		t.Fatal(err)
	}
	away, err := trackerAway(dir, file)
	if err != nil || away == nil || away.ID != "m1" {
		t.Fatal(away, err)
	}
	away.connection, away.ca = "postgres://glitchtip:pw@203.0.113.1:5432/glitchtip?sslmode=verify-full", []byte("authority")
	extra := map[string]string{}
	keys, err := addTracker(t.Context(), dir, c, file, away, true, "", extra)
	if err != nil || extra[sentryDSN] != keys.DSN("errors.boat.example.com", "server") || extra["PAPERBOAT_SENTRY_INTERNAL_ADDRESS"] != "" {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "server", "data", installation.TrackerSetupFile)
	raw, err := os.ReadFile(path)
	var left installation.TrackerSetup
	if err != nil || json.Unmarshal(raw, &left) != nil || left.Machine != "m1" || left.Host != "errors.boat.example.com" || left.Connection != away.connection || string(left.CA) != "authority" {
		t.Fatal(err, left.Machine, left.Host)
	}

	there := t.TempDir()
	connection, err := containers.TakeTrackerSetup(there, left)
	if err != nil || !strings.Contains(connection, "sslrootcert=") || containers.PrepareTrackerFrom(there, left, connection) != nil {
		t.Fatal(err)
	}
	if got, err := containers.LoadTrackerKeys(there, false); err != nil || got.Token != keys.Token {
		t.Error("the other machine has other keys", err)
	}

	two, _ := settings.Parse("PAPERBOAT_PARTS=server,tracker\nPAPERBOAT_SENTRY_DSN=https://key@tracker.example.net/7\n")
	both := containers.ServerConfig{Domain: c.Domain, Tracker: "errors.boat.example.com"}
	if _, err := addTracker(t.Context(), dir, both, two, nil, true, "", map[string]string{}); err == nil {
		t.Error("two trackers were taken")
	}
	if same, err := containers.LoadTrackerKeys(dir, false); err != nil || same.Token != keys.Token {
		t.Error("a refused apply changed the token", err)
	}
	if _, err := addTracker(t.Context(), dir, c, file, nil, true, "", map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("the database's password is left for a machine that is gone")
	}
	if m, err := containers.LoadTrackerMachine(dir); m != nil || err != nil {
		t.Error("the machine is still known", err)
	}
	if again, err := containers.LoadTrackerKeys(dir, true); err != nil || again.Token == keys.Token || again.Projects["pb"] != keys.Projects["pb"] {
		t.Error("the machine that is gone can still read errors", err)
	}
	here, _ := settings.Parse("PAPERBOAT_PARTS=server,tracker\n")
	if away, err := trackerAway(dir, here); away != nil || err != nil {
		t.Error("the tracker here is also elsewhere", err)
	}
}

func TestTheTrackersMachineGoesBackWhenItFails(t *testing.T) {
	dir := t.TempDir()
	before, applied := &installation.TrackerMachine{ID: "m1", Address: "203.0.113.7"}, []string{}
	fail := true
	apply := func(context.Context, io.Writer) error {
		now, err := containers.LoadTrackerMachine(dir)
		if err != nil {
			return err
		}
		if now == nil {
			applied = append(applied, "none")
		} else {
			applied = append(applied, now.ID)
		}
		if fail {
			fail = false
			return errors.New("no")
		}
		return nil
	}
	if err := containers.SaveTrackerMachine(dir, before); err != nil {
		t.Fatal(err)
	}
	if err := changeTrackerMachine(t.Context(), dir, &installation.TrackerMachine{ID: "m2", Address: "203.0.113.8"}, apply, io.Discard); err == nil {
		t.Error("a failure was not said")
	}
	if now, err := containers.LoadTrackerMachine(dir); err != nil || now == nil || *now != *before {
		t.Error("the former machine is not back", now, err)
	}
	if err := changeTrackerMachine(t.Context(), dir, nil, apply, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(applied, " "); got != "m2 m1 none" {
		t.Error(got)
	}
}

func TestGuestOf(t *testing.T) {
	guest, err := guestOf("127.0.0.1", "203.0.113.1") // the way there is loopback on every machine
	if err != nil || guest.Listen.String() != "127.0.0.1" || guest.Reach.String() != "203.0.113.1" || guest.From.String() != "127.0.0.1" {
		t.Error(guest, err)
	}
	if _, err := guestOf("tracker.example.com", ""); err == nil {
		t.Error("a name was taken for an address")
	}
}

// The database may have gone back to a moment before the tracker was added: it is made again, and its failure stops nothing.
func TestGoingBackMakesTheTrackersDatabaseAgain(t *testing.T) {
	before := remakeTracker
	t.Cleanup(func() { remakeTracker = before })
	made, failed := 0, error(nil)
	remakeTracker = func(context.Context) error { made++; return failed }
	with := parseSettings(t, "PAPERBOAT_PARTS=server,database,tracker\n")
	without := parseSettings(t, "PAPERBOAT_PARTS=server,database\n")
	var said strings.Builder
	trackerAgain(t.Context(), t.TempDir(), with, &said)
	trackerAgain(t.Context(), t.TempDir(), without, &said)
	if made != 1 || said.Len() != 0 {
		t.Fatalf("made %d times, said %q", made, said.String())
	}
	failed = errors.New("no room")
	trackerAgain(t.Context(), t.TempDir(), with, &said)
	if !strings.Contains(said.String(), "no room. Run pbh apply") {
		t.Fatalf("said %q", said.String())
	}
}
