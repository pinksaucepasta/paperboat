package config

import (
	"errors"
	"net/mail"
	"net/url"
	"time"
)

type TransactionalMail struct {
	Endpoint      string `json:"endpoint"`
	From          string `json:"from"`
	ConsoleOrigin string `json:"console_origin"`
	// SiteURL is the marketing site origin: the lockup in every mail links to it and the footer names its host.
	// Empty links and names the console instead.
	SiteURL                   string `json:"site_url"`
	InvitationLifetimeSeconds int64  `json:"invitation_lifetime_seconds"`
	// InvitationMailDedupSeconds: a new invitation to an address that already got one for the same
	// team within this window sends no mail (pending or cancelled and re-created). Resend always mails.
	InvitationMailDedupSeconds int64 `json:"invitation_mail_dedup_seconds"`
	// AbuseMailbox is where abuse reports and takedown replies go: named in takedown mail, served to
	// clients (the marketing abuse page) in /v1/client-configuration. Empty means none is published.
	AbuseMailbox string `json:"abuse_mailbox"`
	// RecordOnly is for test deployments: mail is queued as usual but never handed to the provider.
	// The dispatcher marks each row 'recorded' and keeps its payload. It wins over a configured key.
	RecordOnly bool `json:"record_only"`
}

// Enabled reports whether mail producers queue mail: a provider key is configured, or mail is only recorded.
func (m TransactionalMail) Enabled(key string) bool { return key != "" || m.RecordOnly }

func (m TransactionalMail) Validate(key string) error {
	if m.InvitationLifetimeSeconds < 60 || m.InvitationLifetimeSeconds > int64(90*24*time.Hour/time.Second) {
		return errors.New("mail invitation_lifetime_seconds must be between 60 and 7776000")
	}
	if m.InvitationMailDedupSeconds < 0 || m.InvitationMailDedupSeconds > int64(30*24*time.Hour/time.Second) {
		return errors.New("mail invitation_mail_dedup_seconds must be between 0 and 2592000")
	}
	if m.AbuseMailbox != "" {
		if address, err := mail.ParseAddress(m.AbuseMailbox); err != nil || address.Address != m.AbuseMailbox {
			return errors.New("mail.abuse_mailbox must be one bare email address")
		}
	}
	// Checked with mail off too: the site URL is also an allowed browser origin.
	if m.SiteURL != "" {
		if u, err := url.Parse(m.SiteURL); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return errors.New("mail.site_url must be an HTTPS origin without credentials, path, query or fragment")
		}
	}
	if !m.Enabled(key) {
		return nil
	}
	if _, err := mail.ParseAddress(m.From); err != nil {
		return errors.New("mail.from must be a verified sender address")
	}
	links := []string{m.ConsoleOrigin}
	if !m.RecordOnly { // recording never calls the endpoint
		links = append(links, m.Endpoint)
	}
	for _, raw := range links {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("mail endpoint and console_origin must be HTTPS URLs without credentials, queries or fragments")
		}
	}
	u, _ := url.Parse(m.ConsoleOrigin)
	if u.Path != "" && u.Path != "/" {
		return errors.New("mail.console_origin must contain only the console origin")
	}
	return nil
}
