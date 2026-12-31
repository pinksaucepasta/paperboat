package transactionalmail

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/serversettings"
	"github.com/pinksaucepasta/paperboat/shared/smtpmail"
)

// The mail server is a setting of the admin panel (serversettings), its password the setting's secret.
//
// Prior art: coolify app/Livewire/SettingsEmail.php (the test goes to the signed-in admin and shows what failed), zitadel
// internal/command/smtp.go (an empty password keeps the stored one, and the test uses the stored settings).

const serverSetting = "mail_server"

var (
	// ErrOff: this server has no mail server.
	ErrOff = errors.New("no mail server is set")
	// ErrPasswordNeeded: the stored password must not go to another host.
	ErrPasswordNeeded = errors.New("another mail server needs its password")
	// ErrPasswordLost: the stored password was encrypted with a key this server no longer has.
	ErrPasswordLost = errors.New("the mail server's password can no longer be decrypted")
	// ErrNoConsole: a mail could not link to the console.
	ErrNoConsole = errors.New("the console has no https address")
)

// InvalidServer names the field that cannot be used.
type InvalidServer string

func (e InvalidServer) Error() string { return string(e) }

// testTimeout ends a test mail before the request that waits for it ends.
const testTimeout = 10 * time.Second

// ServerSettings is the mail server as the admin panel shows it: never with its password.
type ServerSettings struct {
	On       bool   `json:"on"`
	Host     string `json:"host,omitempty"`
	Port     int    `json:"port,omitempty"`
	Username string `json:"username,omitempty"`
	Sender   string `json:"sender,omitempty"`
	// PasswordLost: see ErrPasswordLost. No mail goes out until it is entered again.
	PasswordLost bool `json:"password_lost,omitempty"`
}

// ServerInput is the mail server as an admin enters it. An empty Password keeps the stored one.
type ServerInput struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
	Sender   string `json:"sender"`
}

// Server is the mail server in use, with its password.
type Server struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"-"`
	// Sender is who every mail comes from, also one that was queued under another setting.
	Sender string `json:"sender"`
}

// On reports whether there is a mail server; without one no mail is queued or sent.
func On(ctx context.Context, q serversettings.Queryer) (on bool, err error) {
	err = q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.installation_settings WHERE name=$1)`, serverSetting).Scan(&on)
	return on, err
}

// OnTx is On for a transaction that then queues mail: the mail server stays until it ends, so that RemoveServer finds every
// mail that waits. It comes before any lock on the queue, as in RemoveServer.
func OnTx(ctx context.Context, tx *db.Tx) (on bool, err error) {
	err = tx.QueryRow(ctx, `SELECT true FROM installation_settings WHERE name=$1 FOR KEY SHARE`, serverSetting).Scan(&on)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return on, err
}

// ReadServer returns the mail server, or nil when there is none.
func ReadServer(ctx context.Context, store *db.DB) (*Server, error) {
	s, sealed, set, err := serversettings.Get[Server](ctx, store.Pool(), serverSetting)
	if err != nil || !set {
		return nil, err
	}
	password, err := store.Unseal(sealed)
	if errors.Is(err, secrets.ErrDecrypt) {
		return nil, fmt.Errorf("%w: %w", ErrPasswordLost, err)
	}
	if err != nil {
		return nil, err
	}
	s.Password = string(password)
	return &s, nil
}

// send hands message to server, from its sender.
func (s *Service) send(ctx context.Context, server Server, message smtpmail.Message) (string, error) {
	message.From = server.Sender
	smtp := smtpmail.Server{Host: server.Host, Port: server.Port, ImplicitTLS: server.Port == 465,
		Username: server.Username, Password: server.Password, IdempotencyHeader: s.Policy.SMTPIdempotencyHeader}
	if s.Deliver != nil {
		return s.Deliver(ctx, smtp, message)
	}
	return smtp.Send(ctx, message)
}

// Send hands one mail to the mail server now, without the queue. Without a mail server it is ErrOff.
func (s *Service) Send(ctx context.Context, message smtpmail.Message) (messageID string, err error) {
	server, err := ReadServer(ctx, s.DB)
	if err != nil {
		return "", err
	}
	if server == nil {
		return "", ErrOff
	}
	return s.send(ctx, *server, message)
}

// Test sends one mail to the address of the admin who asks.
func (s *Service) Test(ctx context.Context, to string) error {
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	message := Compose(s.Policy, to, "Paperboat can send mail", Content{Heading: "Your mail server works",
		Paragraphs: []string{"This is the test mail you asked for in the admin panel."}, Why: "You got this because you pressed “Send test mail” in the admin panel."})
	_, err := s.Send(ctx, smtpmail.Message{ID: "mail_test_" + uuid.NewString(), Date: time.Now(), To: message.To, Subject: message.Subject, Text: message.Text, HTML: message.HTML})
	return err
}

// Settings is what the admin panel shows.
func (s *Service) Settings(ctx context.Context) (ServerSettings, error) {
	return readSettings(ctx, s.DB.Pool(), s.DB.Unseal)
}

func readSettings(ctx context.Context, q serversettings.Queryer, unseal func([]byte) ([]byte, error)) (ServerSettings, error) {
	s, sealed, set, err := serversettings.Get[Server](ctx, q, serverSetting)
	if err != nil || !set {
		return ServerSettings{}, err
	}
	_, err = unseal(sealed)
	lost := errors.Is(err, secrets.ErrDecrypt)
	if err != nil && !lost {
		return ServerSettings{}, err
	}
	return ServerSettings{On: true, Host: s.Host, Port: s.Port, Username: s.Username, Sender: s.Sender, PasswordLost: lost}, nil
}

func (in ServerInput) clean() (ServerInput, error) {
	in.Host, in.Username, in.Sender = strings.TrimSpace(in.Host), strings.TrimSpace(in.Username), strings.TrimSpace(in.Sender)
	unprintable := func(v string) bool { return strings.ContainsFunc(v, unicode.IsControl) }
	sender, err := mail.ParseAddress(in.Sender)
	switch {
	case in.Host == "" || len(in.Host) > 253 || strings.ContainsAny(in.Host, ":/@ ") || unprintable(in.Host):
		return in, InvalidServer("Enter the mail server's name without https:// or a port, such as smtp.example.com.")
	case in.Port != 465 && in.Port != 587:
		return in, InvalidServer("Use port 587 or 465. Paperboat sends mail only over an encrypted connection.")
	case in.Username == "" || len(in.Username) > 320 || unprintable(in.Username):
		return in, InvalidServer("Enter the user name of the mail account.")
	case len(in.Password) > 1024 || unprintable(in.Password):
		return in, InvalidServer("This password cannot be used. It has more than 1024 characters or a line break.")
	case err != nil || len(in.Sender) > 400 || len(sender.Address) > 254 || unprintable(in.Sender):
		return in, InvalidServer("Enter the address mail comes from, such as paperboat@example.com.")
	}
	return in, nil
}

// SaveServer sets or changes the mail server. The next mail of every server process uses it.
func (s *Service) SaveServer(ctx context.Context, admin string, in ServerInput) (ServerSettings, error) {
	in, err := in.clean()
	if err != nil {
		return ServerSettings{}, err
	}
	if !config.IsHTTPSOrigin(s.Policy.ConsoleOrigin) {
		return ServerSettings{}, ErrNoConsole
	}
	out := ServerSettings{On: true, Host: in.Host, Port: in.Port, Username: in.Username, Sender: in.Sender}
	err = s.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := lockServerTx(ctx, tx); err != nil {
			return err
		}
		before, err := readSettings(ctx, tx, tx.Unseal)
		if err != nil {
			return err
		}
		if in.Password == "" && !strings.EqualFold(before.Host, in.Host) {
			return ErrPasswordNeeded
		}
		if in.Password == "" && before.PasswordLost {
			return ErrPasswordLost
		}
		server := Server{Host: in.Host, Port: in.Port, Username: in.Username, Sender: in.Sender}
		if err = serversettings.SetTx(ctx, tx, serverSetting, server, []byte(in.Password), admin); err != nil {
			return err
		}
		changes := serverChanges(before, out)
		if in.Password != "" {
			changes = append(changes, audit.Change{Field: "password", After: "changed"})
		}
		return serverEventTx(ctx, tx, admin, "mail_server.changed", changes)
	})
	return out, err
}

// RemoveServer turns mail off. Mail that still waits is dropped: it must not go out when another server is set much later.
func (s *Service) RemoveServer(ctx context.Context, admin string) error {
	// Read committed: what was queued while the removal waited for its lock (OnTx) must be seen.
	return s.DB.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := lockServerTx(ctx, tx); err != nil {
			return err
		}
		before, err := readSettings(ctx, tx, tx.Unseal)
		if err != nil || !before.On {
			return err
		}
		if err = serversettings.RemoveTx(ctx, tx, serverSetting); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE transactional_mail_outbox SET state='cancelled',payload='{}' WHERE state='queued'`); err != nil {
			return err
		}
		return serverEventTx(ctx, tx, admin, "mail_server.removed", serverChanges(before, ServerSettings{}))
	})
}

func lockServerTx(ctx context.Context, tx *db.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('mail-server',0))`)
	return err
}

func serverChanges(before, after ServerSettings) (out []audit.Change) {
	port := func(s ServerSettings) string {
		if !s.On {
			return ""
		}
		return strconv.Itoa(s.Port)
	}
	for _, c := range [][3]string{{"host", before.Host, after.Host}, {"port", port(before), port(after)}, {"username", before.Username, after.Username}, {"sender", before.Sender, after.Sender}} {
		if c[1] != c[2] {
			out = append(out, audit.Change{Field: c[0], Before: c[1], After: c[2]})
		}
	}
	return out
}

func serverEventTx(ctx context.Context, tx *db.Tx, admin, event string, changes []audit.Change) error {
	return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: admin, ActorType: audit.ActorAdmin, EventType: event, ResourceType: "mail_server", ResourceID: "mail-server", Changes: changes})
}
