package smtpmail

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"math/big"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"net/textproto"
	"slices"
	"strings"
	"testing"
	"time"
)

const testPassword = "test-password-value"

// fakeServer speaks enough SMTP for one mail per connection. replies overrides the answer to a verb ("DATA." is the
// answer to the finished mail, "" hangs up instead of answering).
type fakeServer struct {
	replies    map[string]string
	noStartTLS bool
	commands   chan string // every line after TLS and sign-in, and "plain:"+line before TLS
	mails      chan string
	Server
}

func startServer(t *testing.T, implicit bool, change func(*fakeServer)) *fakeServer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"mail.example.test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	raw, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(raw)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	roots := x509.NewCertPool()
	roots.AddCert(certificate)
	s := &fakeServer{commands: make(chan string, 100), mails: make(chan string, 10), Server: Server{Host: "mail.example.test", Port: 587, ImplicitTLS: implicit,
		Username: "test-user", Password: testPassword, IdempotencyHeader: "Example-Idempotency-Key", rootCAs: roots,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			if address != "mail.example.test:587" {
				t.Errorf("dialled %s", address)
			}
			return (&net.Dialer{}).DialContext(ctx, network, listener.Addr().String())
		}}}
	if change != nil {
		change(s)
	}
	config := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{raw}, PrivateKey: key}}}
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go s.serve(connection, config, implicit)
		}
	}()
	return s
}

func (s *fakeServer) serve(connection net.Conn, config *tls.Config, secure bool) {
	defer func() { _ = connection.Close() }()
	if secure {
		connection = tls.Server(connection, config)
	}
	lines := bufio.NewReader(connection)
	say := func(verb, fallback string) bool {
		reply, changed := s.replies[verb]
		if !changed {
			reply = fallback
		}
		_, err := io.WriteString(connection, reply+"\r\n")
		return err == nil && reply != ""
	}
	if !say("greeting", "220 ready") {
		return
	}
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimSpace(line)
		verb, _, _ := strings.Cut(strings.ToUpper(line), " ")
		if !secure {
			line = "plain:" + line
		}
		s.commands <- line
		ok := true
		switch verb {
		case "EHLO":
			offer := "250-mail.example.test\r\n250 AUTH PLAIN"
			if !secure && !s.noStartTLS {
				offer = "250-mail.example.test\r\n250 STARTTLS"
			}
			ok = say(verb, offer)
		case "STARTTLS":
			if s.noStartTLS {
				ok = say(verb, "502 no")
				continue
			}
			ok = say(verb, "220 go")
			connection, secure = tls.Server(connection, config), true
			lines = bufio.NewReader(connection)
		case "AUTH":
			ok = say(verb, "235 welcome")
		case "DATA":
			if ok = say(verb, "354 go on"); !ok || s.replies[verb] != "" {
				continue
			}
			var content strings.Builder
			for {
				line, err := lines.ReadString('\n')
				if err != nil {
					return
				}
				if line == ".\r\n" {
					break
				}
				content.WriteString(strings.TrimPrefix(line, "."))
			}
			s.mails <- content.String()
			ok = say("DATA.", "250 taken")
		default:
			ok = say(verb, "250 ok")
		}
		if !ok {
			return
		}
	}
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
		first, second := <-s.mails, <-s.mails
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
			line := <-s.commands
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
			s := startServer(t, true, func(s *fakeServer) { s.replies = map[string]string{tc.verb: tc.reply} })
			id, err := s.Send(t.Context(), testMessage())
			var failure *Error
			if id != "" || !errors.As(err, &failure) || failure.Step != tc.step || failure.Code != tc.code || Refused(err) != tc.final || Untold(err) != tc.untold {
				t.Fatalf("id=%q err=%#v", id, err)
			}
			if tc.code != 0 && strings.Contains(err.Error(), "example.test") {
				t.Fatalf("the server's words are in the text: %v", err)
			}
		})
	}
}

func TestATakenMailIsSentEvenWhenTheGoodbyeFails(t *testing.T) {
	s := startServer(t, true, func(s *fakeServer) { s.replies = map[string]string{"QUIT": ""} })
	if id, err := s.Send(t.Context(), testMessage()); err != nil || id == "" {
		t.Fatalf("id=%q err=%v", id, err)
	}
}

func TestThePasswordNeverLeavesWithoutTrustedTLS(t *testing.T) {
	for name, change := range map[string]func(*fakeServer){
		"no STARTTLS":           func(s *fakeServer) { s.noStartTLS = true },
		"untrusted certificate": func(s *fakeServer) { s.rootCAs = x509.NewCertPool() },
		"other name":            func(s *fakeServer) { s.Host, s.Dial = "other.example.test", redial(s.Dial) },
	} {
		t.Run(name, func(t *testing.T) {
			s := startServer(t, false, change)
			if _, err := s.Send(t.Context(), testMessage()); err == nil || Refused(err) {
				t.Fatalf("err = %v", err)
			}
			for {
				select {
				case line := <-s.commands:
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

func redial(dial func(context.Context, string, string) (net.Conn, error)) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dial(ctx, network, "mail.example.test:587")
	}
}

func TestACancelledSendEndsAtOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	s := startServer(t, true, nil)
	s.Dial = func(context.Context, string, string) (net.Conn, error) {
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
