// Package mailtest gives tests a mail server, checks that a message uses the shared mail layout and writes it out for review.
package mailtest

import (
	"context"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
)

var rawTime = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}`)

// Policy is the mail configuration every layout test renders with.
var Policy = config.TransactionalMail{ConsoleOrigin: "https://console.example.test", SiteURL: "https://site.example.test"}

// Password is the mail server's in tests.
const Password = "not-a-real-password"

// On gives store a mail server and a support email and returns what removes it: run that before the store closes. Nothing reaches that server;
// tests look at the queue, or set transactionalmail.Service.Deliver.
func On(t *testing.T, store *db.DB) (off func()) {
	t.Helper()
	sealed, err := store.Seal([]byte(Password))
	if err != nil { // the test needs no key of its own
		store.SetEncryptionKey("test-encryption-key")
		sealed, err = store.Seal([]byte(Password))
	}
	if err == nil {
		_, err = store.Pool().Exec(context.Background(), `INSERT INTO paperboat.installation_settings(name,value,sealed,updated_by)
 VALUES('mail_server','{"host":"smtp.example.test","port":587,"username":"sender","sender":"Paperboat <mail@example.test>"}',$1,'operator_test'),
 ('links','{"support_email":"contact@mail.example.test"}',NULL,'operator_test') ON CONFLICT DO NOTHING`, sealed)
	}
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		if _, err := store.Pool().Exec(context.Background(), `DELETE FROM paperboat.installation_settings WHERE name IN ('mail_server','links')`); err != nil {
			t.Error(err)
		}
	}
}

// Check fails unless m is branded in HTML and plain text, with button as its one link target (empty: no button).
// Each of texts must appear in both bodies, and no raw timestamp may. With PB_EMAIL_PREVIEW_DIR set it writes <name>.html and <name>.txt there.
func Check(t *testing.T, name string, m transactionalmail.Message, button string, texts ...string) {
	t.Helper()
	for _, want := range texts {
		if !strings.Contains(m.HTML, want) || !strings.Contains(m.Text, want) {
			t.Errorf("%s: HTML or text lacks %q", name, want)
		}
	}
	if rawTime.MatchString(m.HTML) || rawTime.MatchString(m.Text) {
		t.Errorf("%s: a raw timestamp is in the mail", name)
	}
	for _, want := range []string{"<!DOCTYPE html>", ">paperboat</a>", `class="mk"`, "Paperboat · site.example.test", "prefers-color-scheme: dark", "max-width:560px"} {
		if !strings.Contains(m.HTML, want) {
			t.Errorf("%s: HTML lacks %q", name, want)
		}
	}
	if strings.Contains(m.HTML, "<script") || strings.Contains(m.HTML, "<img") {
		t.Errorf("%s: HTML has a script or an image (the mark is table cells)", name)
	}
	if !strings.Contains(m.Text, "Paperboat · site.example.test") || strings.Contains(m.Text, "<p ") || strings.Contains(m.Text, "<a ") {
		t.Errorf("%s: text alternative lacks the footer or holds markup:\n%s", name, m.Text)
	}
	if button != "" && (!strings.Contains(m.HTML, `href="`+html.EscapeString(button)+`"`) || !strings.Contains(m.Text, button)) {
		t.Errorf("%s: button URL %q missing from HTML or text", name, button)
	}
	if button == "" && strings.Contains(m.HTML, `class="btn"`) {
		t.Errorf("%s: unexpected button", name)
	}
	if len(m.To) != 1 || m.Subject == "" {
		t.Errorf("%s: to=%v subject=%q", name, m.To, m.Subject)
	}
	if dir := os.Getenv("PB_EMAIL_PREVIEW_DIR"); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for ext, body := range map[string]string{".html": m.HTML, ".txt": "Subject: " + m.Subject + "\n\n" + m.Text} {
			if err := os.WriteFile(filepath.Join(dir, name+ext), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}
