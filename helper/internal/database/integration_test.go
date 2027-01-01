package database

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestIntegration is one step of helper/deploy/test-selfhost-database.sh, which builds this test binary and runs it as root in
// throwaway containers: PB_IT names the step, /root/keys.json holds the machine keys, and settings come from the
// environment.
func TestIntegration(t *testing.T) {
	step := os.Getenv("PB_IT")
	if step == "" {
		t.Skip("helper/deploy/test-selfhost-database.sh runs this")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	out := os.Stderr
	fail := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	say := func(text string) { os.Stdout.WriteString("IT:" + text + "\n") }
	settings := func() Backups {
		b, err := ParseBackups(func(name string) (string, error) {
			if file := os.Getenv(name + "_FILE"); file != "" {
				data, err := os.ReadFile(file)
				return string(data), err
			}
			return os.Getenv(name), nil
		})
		fail(err)
		return b
	}
	keys := func() MachineKeys {
		var k MachineKeys
		if err := readJSON("/root/keys.json", &k); errors.Is(err, os.ErrNotExist) {
			recovery, err := NewRecoveryKey()
			fail(err)
			k, err = recovery.MachineKeys()
			fail(err)
			data, err := json.Marshal(k)
			fail(err)
			fail(os.WriteFile("/root/keys.json", data, 0o600))
		} else {
			fail(err)
		}
		return k
	}
	switch step {
	case "install":
		dsn, err := Install(ctx, out)
		fail(err)
		say(dsn)
	case "tracker":
		dsn, err := Tracker(ctx, os.Getenv("IT_DSN"))
		fail(err)
		say(dsn)
	case "tracker-elsewhere":
		dsn, err := TrackerElsewhere(ctx, os.Getenv("IT_DSN"), "tracker-pw")
		fail(err)
		say(dsn)
	case "install-for":
		from := []netip.Addr{netip.MustParseAddr(os.Getenv("IT_FROM"))}
		dsn, ca, err := InstallFor(ctx, out, netip.MustParseAddr(os.Getenv("IT_LISTEN")), "", from)
		fail(err)
		fail(os.WriteFile("/root/ca.crt", ca, 0o644))
		say(dsn)
	case "install-guest":
		listen := netip.MustParseAddr(os.Getenv("IT_LISTEN"))
		_, dsn, ca, err := InstallWithGuest(ctx, out, Guest{Listen: listen, Reach: listen, From: netip.MustParseAddr(os.Getenv("IT_FROM"))})
		if err != nil {
			say("refused: " + err.Error())
			return
		}
		fail(os.WriteFile("/root/ca.crt", ca, 0o644))
		say(dsn)
	case "check-existing":
		if err := CheckExisting(ctx, os.Getenv("IT_DSN")); err != nil {
			say("refused: " + err.Error())
		} else {
			say("ok")
		}
	case "host-key":
		port, err := strconv.Atoi(os.Getenv("IT_PORT"))
		fail(err)
		key, fingerprint, err := HostKey(ctx, os.Getenv("IT_HOST"), port)
		fail(err)
		if !strings.HasPrefix(fingerprint, "SHA256:") {
			t.Fatal(fingerprint)
		}
		say(key)
	case "test-place":
		if err := TestPlace(ctx, settings(), keys()); errors.Is(err, ErrForeignBackups) {
			say("foreign")
		} else {
			fail(err)
			say("ok")
		}
	case "set-backups":
		fail(SaveMachineKeys(keys())) // as pbh apply does; the scheduled check reads them
		fail(SetBackups(ctx, out, settings(), keys(), "v-test"))
	case "scheduled":
		fail(RunScheduled(ctx, out, "v-test", strings.Fields(os.Getenv("IT_ARGS"))))
	case "uninstall":
		fail(Uninstall(ctx, os.Getenv("IT_KEEP") == "true"))
	default:
		t.Fatal("unknown step " + step)
	}
}
