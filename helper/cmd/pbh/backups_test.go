package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/database"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
)

func parseSettings(t *testing.T, text string) *settings.File {
	t.Helper()
	file, err := settings.Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

// fakeBackups replaces what changes the machine; keys starts empty.
type fakeBackups struct {
	keys   *database.MachineKeys
	locked []byte
	access containers.DatabaseAccess
	set    []database.Backups
}

func useFakeBackups(t *testing.T) *fakeBackups {
	f := &fakeBackups{}
	set, load, save, recovery := setBackups, loadMachineKeys, saveMachineKeys, saveRecovery
	t.Cleanup(func() { setBackups, loadMachineKeys, saveMachineKeys, saveRecovery = set, load, save, recovery })
	setBackups = func(_ context.Context, _ io.Writer, b database.Backups, _ database.MachineKeys, _ string) error {
		f.set = append(f.set, b)
		return nil
	}
	loadMachineKeys = func() (database.MachineKeys, error) {
		if f.keys == nil {
			return database.MachineKeys{}, os.ErrNotExist
		}
		return *f.keys, nil
	}
	saveMachineKeys = func(k database.MachineKeys) error { f.keys = &k; return nil }
	saveRecovery = func(_ context.Context, a containers.DatabaseAccess, locked []byte) error {
		f.locked, f.access = locked, a
		return nil
	}
	return f
}

func shownKey(t *testing.T, text string) database.RecoveryKey {
	t.Helper()
	at := strings.Index(text, "pbrk-")
	if at < 0 {
		t.Fatalf("no recovery key in %q", text)
	}
	key, err := database.ParseRecoveryKey(strings.Fields(text[at:])[0])
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// What a restore gets is complete: the settings, the files they name wherever those are, and the keys the server made.
func TestTheKeysAndSettingsGoIntoTheDatabaseLocked(t *testing.T) {
	f, dir := useFakeBackups(t), t.TempDir()
	useSettings(t, "")
	made := filepath.Join(dir, "server", "data", "session_keys")
	for path, content := range map[string]string{made: "made", filepath.Join(dir, "server", "data", "maintenance.json"): "{}"} {
		if err := containers.WritePrivateFile(path, []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	token, authority := writeInput(t, "token", "the-token"), writeInput(t, "ca", "the-authority")
	file := parseSettings(t, "# mine\nPAPERBOAT_PARTS=server\nPAPERBOAT_REGISTRY_TOKEN_FILE="+token+"\nPAPERBOAT_DATABASE_DSN=postgres://u:p@db.example.test/x?sslrootcert="+authority+"\n")
	var out bytes.Buffer
	if err := protect(t.Context(), dir, file, "example.test/server:1", database.Backups{}, false, &out); err != nil {
		t.Fatal(err)
	}
	key := shownKey(t, out.String())
	bundle, err := key.Open(f.locked)
	if err != nil {
		t.Fatal(err)
	}
	restored := parseSettings(t, string(bundle.Files[settingsPath]))
	if got := bundle.Files[restored.Get("PAPERBOAT_REGISTRY_TOKEN_FILE")]; string(got) != "the-token\n" {
		t.Errorf("the token's file holds %q", got)
	}
	found := false
	if _, err := placeCertificates(strings.ReplaceAll(restored.Get(databaseSetting), "sslrootcert=", "ignored="), nil); err != nil {
		t.Fatal(err)
	}
	for path, content := range bundle.Files {
		found = found || string(content) == "the-authority\n" && filepath.Dir(path) == filepath.Join(filepath.Dir(settingsPath), "restored")
	}
	if !found || string(bundle.Files[made]) != "made" || len(bundle.Files) != 4 || bundle.Release != version {
		t.Errorf("the bundle of %s has %d files, the authority: %v", bundle.Release, len(bundle.Files), found)
	}
	if strings.Contains(out.String(), "the-token") || len(f.set) != 0 {
		t.Errorf("said %q, backups set %d times", out.String(), len(f.set))
	}
	// The same key from then on, and it is not shown again.
	out.Reset()
	if err := protect(t.Context(), dir, file, "example.test/server:1", database.Backups{}, false, &out); err != nil || strings.Contains(out.String(), "pbrk-") {
		t.Fatalf("%v, said %q", err, out.String())
	}
	if _, err := key.Open(f.locked); err != nil {
		t.Fatal(err)
	}
}

func TestBackupsFollowTheFile(t *testing.T) {
	f, dir := useFakeBackups(t), t.TempDir()
	useSettings(t, "")
	const text = "PAPERBOAT_PARTS=server,database\n"
	const place = "PAPERBOAT_BACKUP_TO_TYPE=disk\nPAPERBOAT_BACKUP_TO_DIR=/mnt/nas\n"
	if err := os.MkdirAll(filepath.Join(dir, "server", "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(text string, unattended bool) error {
		file := parseSettings(t, text)
		b, err := backupsIn(file)
		if err != nil {
			return err
		}
		return protect(t.Context(), dir, file, "example.test/server:1", b, unattended, io.Discard)
	}
	// Off: no key, nothing stored, and what was on goes off.
	if err := run(text, false); err != nil || f.keys != nil || f.locked != nil || len(f.set) != 1 || f.set[0].Schedule != "" {
		t.Fatalf("off: %v %+v", err, f)
	}
	// Nobody would see a key made by an update.
	if err := run(text+place, true); !errors.Is(err, errNoRecoveryKey) || f.keys != nil || len(f.set) != 1 {
		t.Fatalf("unattended: %v %+v", err, f)
	}
	if err := run(text+place, false); err != nil || f.keys == nil || f.locked == nil || len(f.set) != 2 || f.set[1].Places[0].Type != "disk" {
		t.Fatalf("on: %v %+v", err, f)
	}
	if err := run(text+place, true); err != nil || len(f.set) != 3 {
		t.Fatalf("an update after that: %v", err)
	}
	for text, want := range map[string]string{
		text + place + "PAPERBOAT_BACKUP_TO_FOLDER=/x\n":                            "no setting PAPERBOAT_BACKUP_TO_FOLDER",
		text + "PAPERBOAT_BACKUP_SCHEDULE=daily\n":                                  "no setting PAPERBOAT_BACKUP_SCHEDULE",
		"PAPERBOAT_PARTS=server\nPAPERBOAT_DATABASE_DSN=postgres://u@h/d\n" + place: "only a database it runs",
	} {
		if err := run(text, false); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", text, err)
		}
	}
}

// The database's own machine prints one line; the server's machine needs nothing else.
func TestADatabaseOnItsOwnMachine(t *testing.T) {
	f := useFakeBackups(t)
	install, check, tracker := installDatabaseFor, checkExisting, installTracker
	t.Cleanup(func() { installDatabaseFor, checkExisting, installTracker = install, check, tracker })
	installTracker = func(_ context.Context, connection string) (string, error) {
		return strings.ReplaceAll(connection, "paperboat", "glitchtip"), nil
	}
	installDatabaseFor = func(_ context.Context, _ io.Writer, listen netip.Addr, _ string, from []netip.Addr) (string, []byte, error) {
		return "postgres://paperboat:secret@" + listen.String() + ":5432/paperboat?sslmode=verify-full&application_name=" + from[0].String(), []byte("the-ca"), nil
	}
	path := useSettings(t, "PAPERBOAT_PARTS=database\nPAPERBOAT_ADDRESS=10.0.0.4\nPAPERBOAT_DATABASE_CLIENTS=10.0.0.5\n")
	file, err := settings.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := applyDatabaseAlone(t.Context(), file, false, &out); err != nil {
		t.Fatal(err)
	}
	key := shownKey(t, out.String())
	code := strings.Fields(out.String()[strings.Index(out.String(), databaseCodePrefix):])[0]
	out.Reset()
	if err := applyDatabaseAlone(t.Context(), file, true, &out); err != nil || out.Len() != 0 {
		t.Fatalf("an update shows %q, %v", out.String(), err)
	}

	// The other machine.
	f.keys = nil
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "server", "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	checked := false
	checkExisting = func(_ context.Context, connection string) error {
		if !strings.Contains(connection, "10.0.0.4:5432") || !strings.Contains(connection, "sslrootcert=") {
			t.Errorf("checked %s", connection)
		}
		checked = true
		return nil
	}
	server := parseSettings(t, "PAPERBOAT_PARTS=server\n"+databaseSetting+"="+code+"\n")
	extra := map[string]string{}
	files, err := databaseElsewhere(t.Context(), dir, server, true, extra)
	if err != nil {
		t.Fatal(err)
	}
	if files["database-ca"] != "the-ca" || !checked || !strings.Contains(extra[databaseSetting], "database-ca") {
		t.Fatalf("the server gets %q and %v", extra[databaseSetting], files)
	}
	if shown := shownDatabase(server); shown != "PostgreSQL at 10.0.0.4:5432" {
		t.Errorf("shown as %q", shown)
	}
	out.Reset()
	if err := protect(t.Context(), dir, server, "example.test/server:1", database.Backups{}, false, &out); err != nil || strings.Contains(out.String(), "pbrk-") {
		t.Fatalf("%v, a second recovery key: %q", err, out.String())
	}
	if _, err := key.Open(f.locked); err != nil {
		t.Fatalf("the one recovery key does not open the settings: %v", err)
	}
	if _, _, err := readDatabaseCode(code[:len(code)-9]); err == nil {
		t.Error("half a code was taken")
	}
}

func TestSetupAsksUntilThePlaceWorks(t *testing.T) {
	key := writeInput(t, "id", "a key")
	a := &answers{t: t, refusePlace: 1, given: [][2]string{{"Where should backups", "disk"}, {"Which folder", "/mnt/gone"}, {"Which subfolder", ""}, // refused, so asked again
		{"Where should backups", "sftp"}, {"What is the SFTP", "nas.example.com"}, {"What is the username", "boat"}, {"Where is the private", key}, {"Which port", ""}, {"Which subfolder", ""},
		{"Is this the right key", "no"}, // somebody else answers there
		{"Where should backups", "ENTER"}, {"What is the SFTP", "ENTER"}, {"What is the username", "ENTER"}, {"Where is the private", "ENTER"}, {"Which port", "ENTER"}, {"Which subfolder", "ENTER"},
		{"Is this the right key", "yes"}}}
	file := parseSettings(t, "PAPERBOAT_PARTS=server,database\n")
	if err := os.WriteFile(key, []byte("-----BEGIN OPENSSH PRIVATE KEY-----\nx\n-----END OPENSSH PRIVATE KEY-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.asker().backups(t.Context(), file); err != nil {
		t.Fatal(err)
	}
	if len(a.given) != 0 || !slices.Equal(a.places, []string{"folder /mnt/gone/paperboat", "SFTP server nas.example.com"}) {
		t.Errorf("left %v, tried %v", a.given, a.places)
	}
	if file.Get("PAPERBOAT_BACKUP_TO_HOST_KEY") != testHostKey || file.Get("PAPERBOAT_BACKUP_TO_DIR") != "" {
		t.Errorf("the file:\n%s", file.Text())
	}
	if shown := shownBackups(file); shown != "SFTP server nas.example.com" {
		t.Error(shown)
	}
	// Nowhere: everything about backups goes. Esc: nothing changes.
	before := file.Text()
	if err := (&answers{t: t, given: [][2]string{{"Where should backups", "ENTER"}, {"What is the SFTP", "ESC"}}}).asker().backups(t.Context(), file); err == nil || file.Text() != before {
		t.Errorf("Esc: %v", err)
	}
	if err := (&answers{t: t, given: [][2]string{{"Where should backups", "none"}}}).asker().backups(t.Context(), file); err != nil {
		t.Fatal(err)
	}
	if got := file.Text(); got != "PAPERBOAT_PARTS=server,database\nPAPERBOAT_BACKUP_TO_TYPE=none\n" {
		t.Errorf("the file:\n%s", got)
	}
}

func TestMoments(t *testing.T) {
	zone := time.FixedZone("here", 2*3600)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, zone)
	for text, want := range map[string]time.Time{"": {}, "latest": {}, "2026-12-22 14:30": time.Date(2026, 12, 22, 14, 30, 0, 0, zone),
		"2026-12-22 14:30:05": time.Date(2026, 12, 22, 14, 30, 5, 0, zone), "2026-12-22T14:30:00Z": time.Date(2026, 12, 22, 14, 30, 0, 0, time.UTC)} {
		if at, err := parseMoment(text, now); err != nil || !at.Equal(want) {
			t.Errorf("%q: %v %v", text, at, err)
		}
	}
	for _, text := range []string{"yesterday", "2026-12-24 12:01", "2026-12-22"} {
		if at, err := parseMoment(text, now); err == nil {
			t.Errorf("%q is taken as %v", text, at)
		}
	}
}

type fakeTurned struct {
	did    *[]string
	accept error
}

func (f fakeTurned) Accept(context.Context, io.Writer) error {
	*f.did = append(*f.did, "accept")
	return f.accept
}
func (f fakeTurned) Undo(context.Context, io.Writer) error {
	*f.did = append(*f.did, "undo")
	return nil
}

// The present state comes back whenever the server does not work with the earlier one, and a server runs in the end.
func TestGoingBackEndsWithAServer(t *testing.T) {
	broken := errors.New("broken")
	for want, fail := range map[string]string{
		"stop turn start accept":          "",
		"stop start":                      "stop",
		"stop turn start":                 "turn",
		"stop turn start stop undo start": "start",
	} {
		var did []string
		step := func(name string) func(context.Context) error {
			return func(context.Context) error {
				did = append(did, name)
				if fail == name {
					fail = "" // the second try works
					return broken
				}
				return nil
			}
		}
		failing := fail != ""
		err := goBackWith(t.Context(), io.Discard, step("stop"), step("start"), func(ctx context.Context) (turned, error) {
			return fakeTurned{did: &did}, step("turn")(ctx)
		})
		if got := strings.Join(did, " "); got != want || (err != nil) != failing {
			t.Errorf("%q, want %q: %v", got, want, err)
		}
	}
}

// Files of the old machine go again when its server does not start here, so that the restore can be tried again.
func TestARestoreThatDoesNotStartLeavesNoFiles(t *testing.T) {
	path := useSettings(t, "")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	apply, release := runApply, takeRelease
	t.Cleanup(func() { runApply, takeRelease = apply, release })
	var ran []string
	works := false
	runApply = func(_ context.Context, _ io.Writer, flags ...string) error {
		ran = append(ran, strings.Join(flags, " "))
		if !works {
			return errors.New("the server does not start")
		}
		return nil
	}
	takeRelease = func(_ context.Context, _, target string, _ io.Writer) error { ran = append(ran, target); return nil }
	dir := t.TempDir()
	r := &restore{dir: dir, tls: "internal", given: parseSettings(t, "PAPERBOAT_ADDRESS=203.0.113.9\n"), out: io.Discard}
	old := parseSettings(t, "PAPERBOAT_PARTS=server,database\nPAPERBOAT_ADDRESS=203.0.113.7\n")
	made := filepath.Join(dir, "server", "data", "session_keys")
	bundle := database.Bundle{Release: "2026.12.1.0", Files: map[string][]byte{path: nil, made: []byte("made")}}
	if err := r.start(t.Context(), bundle, old); err == nil {
		t.Fatal("no error")
	}
	for _, path := range []string{path, made} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s is left: %v", path, err)
		}
	}
	other := []byte("the keys of another installation")
	if err := os.WriteFile(made, other, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.start(t.Context(), bundle, old); err == nil {
		t.Fatal("a file of somebody else was replaced")
	}
	if kept, err := os.ReadFile(made); err != nil || string(kept) != string(other) {
		t.Errorf("the file that was there is gone: %v", err)
	}
	if err := os.Remove(made); err != nil {
		t.Fatal(err)
	}
	works = true
	if err := r.start(t.Context(), bundle, old); err != nil {
		t.Fatal(err)
	}
	if file, err := settings.Load(path); err != nil || file.Get("PAPERBOAT_ADDRESS") != "203.0.113.9" {
		t.Errorf("the settings: %v", err)
	}
	if want := []string{"2026.12.1.0", "--restoring --tls internal", "2026.12.1.0", "--restoring --tls internal"}; !slices.Equal(ran, want) {
		t.Errorf("ran %q", ran)
	}
}
