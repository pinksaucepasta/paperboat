package report

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/nodemetrics"
	"github.com/pinksaucepasta/paperboat/shared/smtpmail"
)

func writeCertificate(t *testing.T, dir, issuer, name string, expires time.Time) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name}, NotBefore: expires.Add(-90 * 24 * time.Hour), NotAfter: expires}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, issuer, name)
	if err = os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(path, name+".crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestOnlyAChangeIsReportedEarly(t *testing.T) {
	report := func(cpu int, disk uint64, checked string) installation.Report {
		at, err := time.Parse(time.RFC3339, checked)
		if err != nil {
			t.Fatal(err)
		}
		return installation.Report{Version: "2026.12.30", CPU: &cpu, MemoryUsedBytes: disk, MemoryBytes: 1000, Disks: []installation.Disk{{Path: "/", UsedBytes: disk, Bytes: 1000}}, Backup: &installation.Backup{CheckedAt: at}}
	}
	sent := report(5, 700, "2026-12-24T01:00:00Z")
	moved := report(5, 700, "2026-12-24T01:00:00Z")
	moved.Address = "203.0.113.9"
	for name, c := range map[string]struct {
		now  installation.Report
		want bool
	}{
		"a little more used":  {report(9, 709, "2026-12-24T01:00:00Z"), false},
		"the disk fills":      {report(5, 805, "2026-12-24T01:00:00Z"), true},
		"the machine is busy": {report(95, 700, "2026-12-24T01:00:00Z"), true},
		"a backup check":      {report(5, 700, "2026-12-24T01:05:00Z"), true},
		"another address":     {moved, true},
	} {
		if got := changed(sent, c.now); got != c.want {
			t.Errorf("%s: changed is %t", name, got)
		}
	}
	if !changed(installation.Report{}, sent) {
		t.Error("the first report waits")
	}
}

func TestAReportIsSignedAndHoldsCertificatesAndBackups(t *testing.T) {
	dir := t.TempDir()
	soon := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
	writeCertificate(t, dir, "ca-one", "api.example.test", soon)
	writeCertificate(t, dir, "ca-two", "api.example.test", soon.Add(48*time.Hour)) // the other issuer's lasts longer and counts
	writeCertificate(t, dir, "ca-one", "get.example.test", soon)
	state := filepath.Join(dir, "state.json")
	if err := os.WriteFile(state, []byte(`{"checked_at":"2026-12-24T01:00:00Z","message":"`+strings.Repeat("é", 300)+`\nmore","problems":{"backup_fresh":"no backup"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	var got installation.Report
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != installation.ReportPath || installation.Verify(r, body, public, time.Now()) != nil || json.Unmarshal(body, &got) != nil {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"refused here"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"watch":{"mail":{"host":"smtp.example.test","port":587},"to":["a@example.test"]},"later":1}}`))
	}))
	defer server.Close()
	o := Options{MachineID: "box", Key: private, ServerURL: server.URL, Client: server.Client(), Parts: []installation.Part{installation.Database, installation.Storage}, Version: "2026.12.30", StateDir: dir}
	var sampler nodemetrics.HostSampler
	report := collect(context.Background(), o, &sampler, sources{backupFile: state, certificates: func(context.Context) ([]string, error) { return []string{dir}, nil },
		storage: func(context.Context) (uint64, uint64, error) { return 8, 10, nil }}, &hourly{})
	if err = report.Validate(); err != nil {
		t.Fatalf("the server would refuse %+v: %v", report, err)
	}
	answer, err := send(context.Background(), o, report)
	if err != nil || answer.Watch == nil || answer.Watch.Mail.Port != 587 {
		t.Fatalf("answer %+v %v", answer.Watch, err)
	}
	if len(got.Certificates) != 2 || got.Certificates[0].Name != "get.example.test" || !got.Certificates[1].ExpiresAt.Equal(soon.Add(48*time.Hour)) {
		t.Fatalf("certificates %+v", got.Certificates)
	}
	if got.Backup == nil || got.Backup.Problems["backup_fresh"] != "no backup" || got.Version != "2026.12.30" || got.Storage == nil || got.Storage.UsedBytes != 8 || got.Storage.Bytes != 10 || got.StorageFolder != containers.StorageFolder(dir) {
		t.Fatalf("report %+v", got)
	}
	if missing, err := backup(filepath.Join(dir, "none.json")); missing != nil || err != nil {
		t.Fatalf("no backups yet: %+v %v", missing, err)
	}
	o.MachineID = "another"
	_, o.Key, _ = ed25519.GenerateKey(nil)
	if _, err = send(context.Background(), o, report); err == nil || !strings.Contains(err.Error(), "401: refused here") {
		t.Fatalf("a refusal: %v", err)
	}
}

// The mail server an admin changes or removes in the panel reaches the watcher with the next report, and nothing of the old one stays.
func TestTheWatcherForgetsARemovedMailServer(t *testing.T) {
	w := newWatcher(Options{StateDir: t.TempDir()})
	for _, step := range []struct{ host, password string }{{"smtp.example.test", "first-password"}, {"other.example.test", "second-password"}, {}} {
		if err := w.keep(installation.Watch{Mail: installation.WatchMail{Host: step.host, Password: step.password}}); err != nil {
			t.Fatal(err)
		}
		files, err := os.ReadDir(w.o.StateDir)
		if err != nil || len(files) != 1 {
			t.Fatalf("files %v, %v", files, err)
		}
		raw, err := os.ReadFile(filepath.Join(w.o.StateDir, watchFile))
		if err != nil || strings.Count(string(raw), "-password") != min(1, len(step.password)) || !strings.Contains(string(raw), step.password) || CannotTell(w.o.StateDir) != (step.host == "") {
			t.Fatalf("after %q: %v, cannot tell %v", step.host, err, CannotTell(w.o.StateDir))
		}
	}
}

func TestTheWatcherTellsAfterThreeMinutesOnceAndWhenItIsBack(t *testing.T) {
	o := Options{MachineID: "w", ServerURL: "https://api.example.test", StateDir: t.TempDir()}
	var sent []string
	var fail error
	start := func() *watcher {
		w := newWatcher(o)
		w.mail = func(_ context.Context, _ installation.Watch, to string, m smtpmail.Message) error {
			if fail != nil {
				return fail
			}
			sent = append(sent, to+" "+m.Subject)
			return nil
		}
		return w
	}
	w := start()
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	look := func(after time.Duration, up bool) error { return w.look(context.Background(), at.Add(after), up) }
	// Nothing can be said before the server told the watcher how.
	if err := errors.Join(look(0, false), look(5*time.Minute, false)); err != nil || len(sent) != 0 {
		t.Fatalf("without a mail server: %v %v", sent, err)
	}
	// A server that says it has no mail server: nothing is sent, and the watcher knows it cannot tell anybody.
	if CannotTell(o.StateDir) {
		t.Fatal("the server has said nothing yet")
	}
	if err := errors.Join(w.keep(installation.Watch{}), look(9*time.Minute, false)); err != nil || len(sent) != 0 || !CannotTell(o.StateDir) {
		t.Fatalf("mail off: %v %v %v", sent, err, CannotTell(o.StateDir))
	}
	if err := w.keep(installation.Watch{Mail: installation.WatchMail{Host: "smtp.example.test", Password: "not-a-real-password"}, To: []string{"a@example.test", "b@example.test"}}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(o.StateDir, watchFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the file holds a password: %v %v", info.Mode(), err)
	}
	w = start()
	if err := errors.Join(look(0, false), look(2*time.Minute+59*time.Second, false)); err != nil || len(sent) != 0 {
		t.Fatalf("too early: %v %v", sent, err)
	}
	fail = errors.New("no mail server")
	if err := look(3*time.Minute, false); err == nil {
		t.Fatal("a mail that failed was not said")
	}
	fail = nil
	if err := errors.Join(look(4*time.Minute, false), look(5*time.Minute, false)); err != nil {
		t.Fatal(err)
	}
	want := []string{"a@example.test Paperboat: api.example.test does not answer", "b@example.test Paperboat: api.example.test does not answer"}
	if !slices.Equal(sent, want) {
		t.Fatalf("told %q", sent)
	}
	w = start() // a restart during the outage does not tell again
	sent = nil
	if err := errors.Join(look(10*time.Minute, false), look(14*time.Minute, false)); err != nil || len(sent) != 0 {
		t.Fatalf("after a restart: %v %v", sent, err)
	}
	if err := errors.Join(look(15*time.Minute, true), look(16*time.Minute, true)); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 2 || !strings.HasSuffix(sent[0], "answers again") {
		t.Fatalf("back: %q", sent)
	}
}

func TestAMachineBehindItsProvidersPublicAddressKeepsIt(t *testing.T) {
	for _, tc := range []struct{ known, local, want string }{
		{"152.0.2.60", "10.0.0.76", "152.0.2.60"},
		{"152.0.2.60", "100.64.0.9", "152.0.2.60"},
		{"152.0.2.60", "152.0.2.61", "152.0.2.61"},
		{"10.0.0.76", "10.0.0.77", "10.0.0.77"},
		{"node.example.test", "10.0.0.76", "node.example.test"},
		{"152.0.2.60", "", "152.0.2.60"},
		{"", "10.0.0.76", "10.0.0.76"},
	} {
		if got := reached(tc.known, tc.local); got != tc.want {
			t.Errorf("known %q, local %q: %q, want %q", tc.known, tc.local, got, tc.want)
		}
	}
}
