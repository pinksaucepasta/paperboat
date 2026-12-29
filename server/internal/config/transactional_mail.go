package config

import (
	"errors"
	"net/mail"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type TransactionalMail struct {
	// SMTPHost is the mail server every mail goes through; empty turns mail off. SMTPPort is 587 (STARTTLS) or 465 (TLS
	// from the first byte); there is no way to send without TLS. The password is secrets.smtp_password.
	SMTPHost     string `json:"smtp_host"`
	SMTPPort     int    `json:"smtp_port"`
	SMTPUsername string `json:"smtp_username"`
	// SMTPIdempotencyHeader names the header by which the mail service drops a mail it already took, if it has one.
	SMTPIdempotencyHeader string `json:"smtp_idempotency_header"`
	From                  string `json:"from"`
	ConsoleOrigin         string `json:"console_origin"`
	// SiteURL is the marketing site origin: the lockup in every mail links to it and the footer names its host.
	// Empty links and names the console instead.
	SiteURL                   string `json:"site_url"`
	InvitationLifetimeSeconds int64  `json:"invitation_lifetime_seconds"`
	// InvitationMailDedupSeconds: a new invitation to an address that already got one for the same
	// team within this window sends no mail (pending or cancelled and re-created). Resend always mails.
	InvitationMailDedupSeconds int64 `json:"invitation_mail_dedup_seconds"`
	// SupportEmail is the one address people write to (support, abuse, appeals, privacy): named in mail and
	// served to clients in /v1/client-configuration. Empty means none is published.
	SupportEmail string `json:"support_email"`
	// PrivacyURL is the privacy policy page served to clients in /v1/client-configuration. Empty means none is published.
	PrivacyURL string `json:"privacy_url"`
}

// smtpHeaderName is a header of the mail service's own: never one a mail already has.
var smtpHeaderName = regexp.MustCompile(`^[A-Za-z0-9]+(-[A-Za-z0-9]+)*-Idempotency-Key$`)

// Enabled reports whether there is a mail server; without one no mail is queued or sent.
func (m TransactionalMail) Enabled() bool { return m.SMTPHost != "" }

func (m TransactionalMail) Validate(password string) error {
	if m.InvitationLifetimeSeconds < 60 || m.InvitationLifetimeSeconds > int64(90*24*time.Hour/time.Second) {
		return errors.New("mail invitation_lifetime_seconds must be between 60 and 7776000")
	}
	if m.InvitationMailDedupSeconds < 0 || m.InvitationMailDedupSeconds > int64(30*24*time.Hour/time.Second) {
		return errors.New("mail invitation_mail_dedup_seconds must be between 0 and 2592000")
	}
	if m.SupportEmail != "" {
		if address, err := mail.ParseAddress(m.SupportEmail); err != nil || address.Address != m.SupportEmail {
			return errors.New("mail.support_email must be one bare email address")
		}
	}
	if m.PrivacyURL != "" {
		if u, err := url.Parse(m.PrivacyURL); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return errors.New("PAPERBOAT_PRIVACY_URL must be an HTTPS URL without credentials")
		}
	}
	// Checked with mail off too: the site URL is also an allowed browser origin.
	if m.SiteURL != "" {
		if u, err := url.Parse(m.SiteURL); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return errors.New("mail.site_url must be an HTTPS origin without credentials, path, query or fragment")
		}
	}
	if !m.Enabled() {
		if m.SMTPUsername != "" || password != "" {
			return errors.New("PAPERBOAT_SMTP_HOST is missing: the mail user or password is set without a mail server")
		}
		return nil
	}
	if strings.ContainsAny(m.SMTPHost, ":/@ \t\r\n\x00") {
		return errors.New("PAPERBOAT_SMTP_HOST must be a host name without scheme or port")
	}
	if m.SMTPPort != 465 && m.SMTPPort != 587 {
		return errors.New("PAPERBOAT_SMTP_PORT must be 587 (STARTTLS) or 465 (TLS)")
	}
	if m.SMTPUsername == "" || password == "" {
		return errors.New("PAPERBOAT_SMTP_USERNAME and PAPERBOAT_SMTP_PASSWORD are required with a mail server")
	}
	if m.SMTPIdempotencyHeader != "" && !smtpHeaderName.MatchString(m.SMTPIdempotencyHeader) {
		return errors.New("PAPERBOAT_SMTP_IDEMPOTENCY_HEADER must be a header name that ends in -Idempotency-Key")
	}
	if _, err := mail.ParseAddress(m.From); err != nil {
		return errors.New("mail.from must be a verified sender address")
	}
	u, err := url.Parse(m.ConsoleOrigin)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return errors.New("mail.console_origin must be an HTTPS origin without credentials, path, query or fragment")
	}
	return nil
}
