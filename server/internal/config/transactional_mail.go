package config

import (
	"errors"
	"net/mail"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// TransactionalMail is what mails say and link to. The mail server itself is set in the admin panel (transactionalmail.Server).
type TransactionalMail struct {
	// SMTPIdempotencyHeader names the header by which the mail service drops a mail it already took, if it has one.
	SMTPIdempotencyHeader string `json:"smtp_idempotency_header"`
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

// IsHTTPSOrigin reports whether raw is https and a host, with nothing that a link under it would carry along.
func IsHTTPSOrigin(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && !u.ForceQuery && u.RawQuery == "" && !strings.Contains(raw, "#") && (u.Path == "" || u.Path == "/")
}

func (m TransactionalMail) Validate() error {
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
	if m.SiteURL != "" {
		if !IsHTTPSOrigin(m.SiteURL) {
			return errors.New("mail.site_url must be an HTTPS origin without credentials, path, query or fragment")
		}
	}
	if m.SMTPIdempotencyHeader != "" && !smtpHeaderName.MatchString(m.SMTPIdempotencyHeader) {
		return errors.New("PAPERBOAT_SMTP_IDEMPOTENCY_HEADER must be a header name that ends in -Idempotency-Key")
	}
	return nil
}
