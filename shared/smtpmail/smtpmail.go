// Package smtpmail hands one mail to an SMTP server over TLS and says whether a failed mail is worth another try.
package smtpmail

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const sendTimeout = 30 * time.Second

// noSuchAddress is the start of a reply that is about the recipient (RFC 3463). Servers also refuse the sender or the
// account at this step, for example with "5.7.1 relay access denied".
var noSuchAddress = regexp.MustCompile(`^5\.(1\.(1|2|3|6|10)|2\.1)\b`)

// Server is one mail account. The password is only ever sent inside TLS: with ImplicitTLS the connection starts with
// it (port 465), otherwise the server must offer STARTTLS (port 587).
type Server struct {
	Host        string
	Port        int
	ImplicitTLS bool
	Username    string
	Password    string
	// IdempotencyHeader names the header a mail service reads to drop a mail it already took. Empty sends none.
	IdempotencyHeader string
	// Dial connects to host:port. Nil dials directly.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)

	// RootCAs is who may sign the server's certificate. Nil is the system's.
	RootCAs *x509.CertPool
}

// Message is one mail. ID and Date must stay the same when it is sent again: the bytes are then the same too, so a
// server that already took it can tell.
type Message struct {
	ID      string
	Date    time.Time
	From    string
	To      []string
	Subject string
	Text    string
	HTML    string
}

// Error names the step that failed. The server's own words can hold an address, so only its code is in the text.
type Error struct {
	Step   string
	Code   int  // the server's reply code, 0 when there was no reply
	Final  bool // see Refused
	Untold bool // see Untold
	cause  error
}

func (e *Error) Error() string {
	if e.Code != 0 {
		text := fmt.Sprintf("mail server refused the %s with code %d", e.Step, e.Code)
		switch {
		case e.Code == 534 || e.Code == 535:
			text += ": check the user name and password"
		case e.Code == 550 || e.Code == 553:
			text += ": check that it accepts this sender and recipient"
		case e.Code >= 400 && e.Code < 500:
			text += ": it cannot take mail right now, try again in a few minutes"
		}
		return text
	}
	var garbled textproto.ProtocolError
	var missing *net.DNSError
	var certificate *tls.CertificateVerificationError
	var network net.Error
	switch {
	case errors.As(e.cause, &garbled): // its text is what the other side sent
		return fmt.Sprintf("mail failed at the %s: what answered there is not a mail server", e.Step)
	case errors.As(e.cause, &missing) && missing.IsNotFound:
		return fmt.Sprintf("mail failed at the %s: the mail server's name was not found", e.Step)
	case errors.As(e.cause, &missing): // its text names the resolver
		return fmt.Sprintf("mail failed at the %s: the mail server's name could not be looked up", e.Step)
	case errors.As(e.cause, &certificate):
		return fmt.Sprintf("mail failed at the %s: the mail server's certificate is not valid", e.Step)
	case errors.As(e.cause, &network) && network.Timeout():
		return fmt.Sprintf("mail failed at the %s: the mail server did not answer in time", e.Step)
	}
	cause := e.cause
	var operation *net.OpError
	if errors.As(cause, &operation) { // its own text names the address behind the server's name
		cause = operation.Err
	}
	return fmt.Sprintf("mail failed at the %s: %v", e.Step, cause)
}

func (e *Error) Unwrap() error { return e.cause }

// maxReply is how much of a server's reply Told repeats, in characters.
const maxReply = 300

// Told is the failure in full for the admin who set the mail server: with the server's own reply, and nothing else it sent.
// Never for a log, because a reply can hold an address.
func (e *Error) Told() string {
	var reply *textproto.Error
	if !errors.As(e.cause, &reply) {
		return e.Error()
	}
	words := []rune(strings.Join(strings.FieldsFunc(reply.Msg, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }), " "))
	return fmt.Sprintf("mail server refused the %s: %d %s", e.Step, reply.Code, string(words[:min(len(words), maxReply)]))
}

// Refused reports whether err is a final no to this one mail, so sending it again cannot help: the server said
// that its address does not exist, or the mail cannot be written. No other 5xx is final: mail services answer one to
// every mail while the sender's domain is not verified yet.
func Refused(err error) bool {
	var failure *Error
	return errors.As(err, &failure) && failure.Final
}

// Untold reports whether the server failed before it heard of this mail's recipient or content: no connection, a refused
// sign-in or a refused sender. The next mail would fail the same way, and this one was surely not taken.
func Untold(err error) bool {
	var failure *Error
	return errors.As(err, &failure) && failure.Untold
}

// Send returns the mail's Message-ID once the server has taken it. After an error the server may still have taken it
// when its answer was lost.
func (s Server) Send(ctx context.Context, message Message) (messageID string, resultErr error) {
	from, to, messageID, content, err := s.compose(message)
	if err != nil {
		return "", &Error{Step: "message", cause: err, Final: true}
	}
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	step, untold := "connection", true
	defer func() {
		if resultErr == nil {
			return
		}
		messageID = ""
		failure := &Error{Step: step, Untold: untold, cause: resultErr}
		var reply *textproto.Error
		if errors.As(resultErr, &reply) {
			failure.Code, failure.Final = reply.Code, step == "recipient" && noSuchAddress.MatchString(reply.Msg)
		} else if ctx.Err() != nil {
			failure.cause = errors.Join(context.Cause(ctx), resultErr)
		}
		resultErr = failure
	}()
	dial := s.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	connection, err := dial(ctx, "tcp", net.JoinHostPort(s.Host, strconv.Itoa(s.Port)))
	if err != nil {
		return "", err
	}
	defer func() { _ = connection.Close() }()
	// A deadline in the past ends whatever read or write is under way when ctx does.
	stop := context.AfterFunc(ctx, func() { _ = connection.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	client, err := s.greet(connection)
	if err != nil {
		return "", err
	}
	step = "sign-in"
	if err = client.Auth(smtp.PlainAuth("", s.Username, s.Password, s.Host)); err != nil {
		return "", err
	}
	step = "sender"
	if err = client.Mail(from); err != nil {
		return "", err
	}
	step, untold = "recipient", false
	for _, address := range to {
		if err = client.Rcpt(address); err != nil {
			return "", err
		}
	}
	step = "content"
	body, err := client.Data()
	if err != nil {
		return "", err
	}
	if _, err = body.Write(content); err != nil {
		return "", err // never body.Close: it would end a cut-off mail as if it were whole
	}
	if err = body.Close(); err != nil {
		return "", err
	}
	// The server has the mail. The goodbye is not waited for: until the caller has noted the mail as sent, a stop of this
	// process sends it twice.
	_, _ = client.Text.Cmd("QUIT")
	return messageID, nil
}

// greet returns a client that speaks TLS, or an error: it never goes on in plain text.
func (s Server) greet(connection net.Conn) (*smtp.Client, error) {
	config := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: s.Host, RootCAs: s.RootCAs}
	if s.ImplicitTLS {
		return smtp.NewClient(tls.Client(connection, config), s.Host)
	}
	client, err := smtp.NewClient(connection, s.Host)
	if err != nil {
		return nil, err
	}
	return client, client.StartTLS(config)
}

func (s Server) compose(m Message) (from string, to []string, messageID string, content []byte, err error) {
	if m.ID == "" || strings.ContainsFunc(m.ID, func(r rune) bool { return r < ' ' || r > '~' }) || len(m.To) == 0 {
		return "", nil, "", nil, errors.New("a mail needs a printable ID and a recipient")
	}
	sender, err := mail.ParseAddress(m.From)
	if err != nil {
		return "", nil, "", nil, errors.New("the sender is not a mail address")
	}
	var toHeader []string
	for _, raw := range m.To {
		recipient, err := mail.ParseAddress(raw)
		if err != nil {
			return "", nil, "", nil, errors.New("a recipient is not a mail address")
		}
		to, toHeader = append(to, recipient.Address), append(toHeader, recipient.String())
	}
	digest := sha256.Sum256([]byte(m.ID))
	key := hex.EncodeToString(digest[:])
	messageID = "<" + key + sender.Address[strings.LastIndexByte(sender.Address, '@'):] + ">"
	var b bytes.Buffer
	header := func(name, value string) { b.WriteString(name + ": " + value + "\r\n") }
	header("From", sender.String())
	header("To", strings.Join(toHeader, ", "))
	// One encoded word per line keeps a long subject under the line limit.
	header("Subject", strings.ReplaceAll(mime.QEncoding.Encode("utf-8", m.Subject), "?= =?", "?=\r\n =?"))
	header("Date", m.Date.UTC().Format(time.RFC1123Z))
	header("Message-ID", messageID)
	if s.IdempotencyHeader != "" {
		header(s.IdempotencyHeader, m.ID)
	}
	header("MIME-Version", "1.0")
	header("Content-Type", "multipart/alternative; boundary="+key+"\r\n")
	parts := multipart.NewWriter(&b)
	err = parts.SetBoundary(key)
	for _, part := range [][2]string{{"text/plain", m.Text}, {"text/html", m.HTML}} {
		if part[1] == "" {
			continue
		}
		w, partErr := parts.CreatePart(textproto.MIMEHeader{"Content-Type": {part[0] + "; charset=utf-8"}, "Content-Transfer-Encoding": {"quoted-printable"}})
		if partErr != nil {
			return "", nil, "", nil, partErr
		}
		encoded := quotedprintable.NewWriter(w)
		_, writeErr := io.WriteString(encoded, part[1])
		err = errors.Join(err, writeErr, encoded.Close())
	}
	err = errors.Join(err, parts.Close())
	return sender.Address, to, messageID, b.Bytes(), err
}
