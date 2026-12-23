// Package teaminbox implements the inbox: a sender asks to send files to a recipient's machine, and
// nothing flows until the recipient decides. Service stores the recipient and sender policies and the
// requests, bounds manifests, and checks the exact machine capability and current team authority under
// a team lock; Consume makes an approval single-use just before the file-transfer credential is
// minted. Delivery receipts go out by mail through a worker.
package teaminbox

import (
	"context"
	"errors"
	"net"
	"net/mail"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/smtpmail"
	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
)

var smtpHostname = regexp.MustCompile(`(?i)^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$`)

type SMTPConfig struct {
	Host           string `json:"host"`
	Port           int    `json:"port"`
	Username       string `json:"username"`
	Password       string `json:"password,omitempty"`
	FromAddress    string `json:"from_address"`
	TLSMode        string `json:"tls_mode"`
	Generation     uint64 `json:"generation"`
	PasswordStored bool   `json:"password_stored"`
}

// SMTPReceiptSender sends receipts through one mail server: a team's own (NewSMTPReceiptSender) or Paperboat's.
type SMTPReceiptSender struct {
	Server smtpmail.Server
	From   string
}

func NewSMTPReceiptSender(config SMTPConfig) (*SMTPReceiptSender, error) {
	if !smtpHostname.MatchString(config.Host) || net.ParseIP(config.Host) != nil || config.Port != 465 && config.Port != 587 ||
		config.TLSMode != "implicit" && config.TLSMode != "starttls" || config.Username == "" || config.Password == "" ||
		len(config.Username) > 320 || len(config.Password) > 4096 || strings.ContainsAny(config.Username, "\r\n\x00") || !validMailbox(config.FromAddress) {
		return nil, ErrInvalid
	}
	return &SMTPReceiptSender{From: config.FromAddress, Server: smtpmail.Server{Host: config.Host, Port: config.Port, ImplicitTLS: config.TLSMode == "implicit",
		Username: config.Username, Password: config.Password, Dial: dialPublicSMTP}}, nil
}

func validMailbox(value string) bool {
	if value == "" || len(value) > 320 || strings.ContainsAny(value, "\r\n\x00") {
		return false
	}
	parsed, err := mail.ParseAddress(value)
	return err == nil && parsed.Address == value
}

// dialPublicSMTP connects to a team's own mail server, and only to a public address: the name is the team's to choose.
func dialPublicSMTP(ctx context.Context, network, address string) (net.Conn, error) {
	host, rawPort, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil {
		return nil, err
	}
	public, err := publicSMTPAddress(ctx, net.DefaultResolver, host, port)
	if err != nil {
		return nil, err
	}
	return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, network, public)
}

func publicSMTPAddress(ctx context.Context, resolver *net.Resolver, host string, port int) (string, error) {
	addresses, err := resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return "", err
	}
	return firstPublicSMTPAddress(addresses, port)
}

func firstPublicSMTPAddress(addresses []netip.Addr, port int) (string, error) {
	for _, address := range addresses {
		if _, refused := lanaddr.PublicOnly(address); !refused {
			return net.JoinHostPort(address.String(), strconv.Itoa(port)), nil
		}
	}
	return "", errors.New("SMTP hostname has no public address")
}

// receiptDeliveryError keeps the mail server's name and answer out of the text; the cause stays reachable.
type receiptDeliveryError struct{ cause error }

func (receiptDeliveryError) Error() string   { return "receipt email delivery failed" }
func (e receiptDeliveryError) Unwrap() error { return e.cause }

func (s *SMTPReceiptSender) SendReceipt(ctx context.Context, message ReceiptMessage) (string, error) {
	if !safeID.MatchString(message.IdempotencyKey) || !validMailbox(message.To) {
		return "", ErrInvalid
	}
	id, err := s.Server.Send(ctx, smtpmail.Message{ID: message.IdempotencyKey, Date: message.Date, From: s.From, To: []string{message.To}, Subject: message.Subject, Text: message.Text})
	if err != nil {
		return "", receiptDeliveryError{cause: err}
	}
	return id, nil
}
