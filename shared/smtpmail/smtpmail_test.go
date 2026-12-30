package smtpmail

import (
	"bufio"
	"context"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"net/textproto"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/smtpmail/smtpmailtest"
)

const testPassword = "test-password-value"

// fakeServer is the test mail server and the client's settings for it.
type fakeServer struct {
	*smtpmailtest.Server
	client Server
}

func (s *fakeServer) Send(ctx context.Context, message Message) (string, error) {
	return s.client.Send(ctx, message)
}

func startServer(t *testing.T, implicit bool, change func(*smtpmailtest.Server)) *fakeServer {
	t.Helper()
	fake := smtpmailtest.Start(t, implicit, change)
	return &fakeServer{Server: fake, client: Server{Host: smtpmailtest.Host, Port: 587, ImplicitTLS: implicit,
		Username: "test-user", Password: testPassword, IdempotencyHeader: "Example-Idempotency-Key", RootCAs: fake.Roots,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			if address != "mail.example.test:587" {
				t.Errorf("dialled %s", address)
			}
			return fake.Dial(ctx, network, address)
		}}}
}

func testMessage() Message {
	return Message{ID: "notice:1:2026-12-23T10:00:00Z", Date: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC), From: "Paperboat <sender@example.test>",
		To: []string{"recipient@example.test"}, Subject: "Größe " + strings.Repeat("ü", 200), Text: "Hello ü\n.\nend", HTML: "<p>Hello ü</p>"}
}

func TestSendsTheSameHTMLAndTextMailOnBothTLSModes(t *testing.T) {
	for _, implicit := range []bool{false, true} {
		s := startServer(t, implicit, nil)
		message := testMessage()
		id, err := s.Send(t.Context(), message)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.Send(t.Context(), message); err != nil {
			t.Fatal(err)
		}
		first, second := <-s.Mails, <-s.Mails
		if first != second {
			t.Fatal("a second try is not the same mail")
		}
		for line := range strings.SplitSeq(first, "\r\n") {
			if len(line) > 998 || strings.Contains(line, "\n") {
				t.Fatalf("a line breaks the mail format: %d bytes", len(line))
			}
		}
		parsed, err := mail.ReadMessage(strings.NewReader(first))
		if err != nil {
			t.Fatal(err)
		}
		subject, err := new(mime.WordDecoder).DecodeHeader(parsed.Header.Get("Subject"))
		if err != nil || subject != message.Subject {
			t.Fatalf("subject %q, %v", subject, err)
		}
		if parsed.Header.Get("Message-ID") != id || !strings.HasSuffix(id, "@example.test>") || parsed.Header.Get("Example-Idempotency-Key") != message.ID ||
			parsed.Header.Get("Date") != "Wed, 23 Dec 2026 10:00:00 +0000" || parsed.Header.Get("To") != "<recipient@example.test>" {
			t.Fatalf("headers: %v", parsed.Header)
		}
		kind, parameters, err := mime.ParseMediaType(parsed.Header.Get("Content-Type"))
		if err != nil || kind != "multipart/alternative" {
			t.Fatalf("content type %q, %v", kind, err)
		}
		parts := multipart.NewReader(parsed.Body, parameters["boundary"])
		for _, want := range [][2]string{{"text/plain; charset=utf-8", strings.ReplaceAll(message.Text, "\n", "\r\n")}, {"text/html; charset=utf-8", message.HTML}} {
			part, err := parts.NextPart()
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(part)
			if err != nil || part.Header.Get("Content-Type") != want[0] || string(body) != want[1] {
				t.Fatalf("part %v = %q, %v", part.Header, body, err)
			}
		}
		var seen []string
		for goodbyes := 0; goodbyes < 2; { // Send does not wait for the server to read its goodbye
			line := <-s.Commands
			if seen = append(seen, line); line == "QUIT" {
				goodbyes++
			}
		}
		auth := "AUTH PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00test-user\x00"+testPassword))
		if !slices.Contains(seen, auth) || !slices.ContainsFunc(seen, func(line string) bool { return strings.HasPrefix(line, "MAIL FROM:<sender@example.test>") }) || !slices.Contains(seen, "RCPT TO:<recipient@example.test>") {
			t.Fatalf("commands: %q", seen)
		}
	}
}

func TestOnlyAMissingAddressIsFinal(t *testing.T) {
	for _, tc := range []struct {
		verb, reply, step string
		code              int
		final, untold     bool
	}{
		{"greeting", "554 go away", "connection", 554, false, true},
		{"AUTH", "535 5.7.8 bad user@example.test", "sign-in", 535, false, true},
		{"MAIL", "550 unknown sender", "sender", 550, false, true},
		{"MAIL", "451 later", "sender", 451, false, true},
		{"RCPT", "550 5.1.1 no such user recipient@example.test", "recipient", 550, true, false},
		{"RCPT", "550 5.1.8 bad sender domain", "recipient", 550, false, false},
		{"RCPT", "554 5.7.1 relay access denied", "recipient", 554, false, false},
		{"RCPT", "450 busy", "recipient", 450, false, false},
		{"DATA", "554 no", "content", 554, false, false},
		{"DATA.", "550 the domain is not verified", "content", 550, false, false},
		{"DATA.", "421 closing", "content", 421, false, false},
		{"DATA.", "", "content", 0, false, false},
	} {
		t.Run(tc.verb+" "+tc.reply, func(t *testing.T) {
			s := startServer(t, true, func(s *smtpmailtest.Server) { s.Replies = map[string]string{tc.verb: tc.reply} })
			id, err := s.Send(t.Context(), testMessage())
			var failure *Error
			if id != "" || !errors.As(err, &failure) || failure.Step != tc.step || failure.Code != tc.code || Refused(err) != tc.final || Untold(err) != tc.untold {
				t.Fatalf("id=%q err=%#v", id, err)
			}
			if tc.code != 0 && (strings.Contains(err.Error(), "example.test") || failure.Told() != "mail server refused the "+tc.step+": "+tc.reply) {
				t.Fatalf("the server's words belong in Told only: %v, %s", err, failure.Told())
			}
		})
	}
}

// Another service on the port may answer with something private, and a mail server with too much.
func TestOnlyAReplyIsRepeated(t *testing.T) {
	for reply, want := range map[string]string{
		"554-first\x07 line\r\n554 second":         "mail server refused the connection: 554 first line second",
		"554 " + strings.Repeat("a", 2*maxReply):   "mail server refused the connection: 554 " + strings.Repeat("a", maxReply),
		"HTTP/1.1 400 Bad Request secret-internal": "mail failed at the connection: what answered there is not a mail server",
	} {
		s := startServer(t, true, func(s *smtpmailtest.Server) { s.Replies = map[string]string{"greeting": reply} })
		_, err := s.Send(t.Context(), testMessage())
		var failure *Error
		if !errors.As(err, &failure) || failure.Told() != want || strings.Contains(err.Error(), "secret") {
			t.Errorf("%.40q: told %v, error %v", reply, failure.Told(), err)
		}
	}
}

// A mail server in one's own network is fine, but what is told names no address behind its name.
func TestAFailureNamesNoAddress(t *testing.T) {
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := closed.Addr().String()
	_ = closed.Close()
	for name, dial := range map[string]func(context.Context, string, string) (net.Conn, error){
		"refused": func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, address)
		},
		"lookup": func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "server misbehaving", Name: "mail.example.test", Server: "127.0.0.53:53"}}
		},
	} {
		_, err := Server{Host: "mail.example.test", Port: 587, Username: "u", Password: testPassword, Dial: dial}.Send(t.Context(), testMessage())
		var failure *Error
		if !errors.As(err, &failure) || !strings.HasPrefix(failure.Told(), "mail failed at the connection: ") || strings.Contains(failure.Told(), "127.0.0") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestATakenMailIsSentEvenWhenTheGoodbyeFails(t *testing.T) {
	s := startServer(t, true, func(s *smtpmailtest.Server) { s.Replies = map[string]string{"QUIT": ""} })
	if id, err := s.Send(t.Context(), testMessage()); err != nil || id == "" {
		t.Fatalf("id=%q err=%v", id, err)
	}
}

func TestThePasswordNeverLeavesWithoutTrustedTLS(t *testing.T) {
	for name, change := range map[string]func(*fakeServer){
		"no STARTTLS":           func(s *fakeServer) { s.NoStartTLS = true },
		"untrusted certificate": func(s *fakeServer) { s.client.RootCAs = x509.NewCertPool() },
		"other name":            func(s *fakeServer) { s.client.Host, s.client.Dial = "other.example.test", s.Dial },
	} {
		t.Run(name, func(t *testing.T) {
			s := startServer(t, false, nil)
			change(s)
			if _, err := s.Send(t.Context(), testMessage()); err == nil || Refused(err) {
				t.Fatalf("err = %v", err)
			}
			for {
				select {
				case line := <-s.Commands:
					if strings.Contains(line, "AUTH") {
						t.Fatalf("signed in: %q", line)
					}
					continue
				default:
				}
				break
			}
		})
	}
}

func TestACancelledSendEndsAtOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	s := startServer(t, true, nil)
	s.client.Dial = func(context.Context, string, string) (net.Conn, error) {
		here, there := net.Pipe()
		t.Cleanup(func() { _ = there.Close() })
		time.AfterFunc(20*time.Millisecond, cancel)
		return here, nil
	}
	started := time.Now()
	if _, err := s.Send(ctx, testMessage()); !errors.Is(err, context.Canceled) || Refused(err) || time.Since(started) > 5*time.Second {
		t.Fatalf("after %v: %v", time.Since(started), err)
	}
}

func TestAMailThatCannotBeWrittenIsRefused(t *testing.T) {
	for name, change := range map[string]func(*Message){
		"sender with a header":    func(m *Message) { m.From = "sender@example.test\r\nBcc: victim@example.test" },
		"recipient with a header": func(m *Message) { m.To = []string{"a@example.test\r\nBcc: victim@example.test"} },
		"id with a header":        func(m *Message) { m.ID = "x\r\nBcc: victim@example.test" },
		"no recipient":            func(m *Message) { m.To = nil },
	} {
		message := testMessage()
		change(&message)
		if _, err := (Server{}).Send(t.Context(), message); !Refused(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	message := testMessage()
	message.Subject = "Hi\r\nBcc: victim@example.test"
	_, _, _, content, err := Server{}.compose(message)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := textproto.NewReader(bufio.NewReader(strings.NewReader(string(content)))).ReadMIMEHeader()
	if err != nil || parsed.Get("Bcc") != "" {
		t.Fatalf("a subject added a header: %v, %v", parsed, err)
	}
}
