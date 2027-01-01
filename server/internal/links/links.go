// Package links is where people get help and read what holds: the support email, the privacy policy and the status page, a
// setting of the admin panel (serversettings), read at every use.
package links

import (
	"context"
	"net/mail"
	"net/url"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/serversettings"
)

const (
	setting   = "links"
	maxLength = 2048
)

// Invalid says which address cannot be used.
type Invalid string

func (e Invalid) Error() string { return string(e) }

// Links are published to everybody (/v1/client-configuration). An empty one is not shown anywhere.
type Links struct {
	// SupportEmail is the one address people write to (support, abuse, appeals, privacy); mails name it too.
	SupportEmail string `json:"support_email"`
	PrivacyURL   string `json:"privacy_url"`
	StatusURL    string `json:"status_url"`
}

func (l Links) check(plans bool) error {
	if l.SupportEmail != "" {
		// It goes into a mailto: link, so nothing in it may start a query.
		address, err := mail.ParseAddress(l.SupportEmail)
		if err != nil || address.Address != l.SupportEmail || len(l.SupportEmail) > 254 || strings.ContainsAny(l.SupportEmail, "?#&%\" <>") {
			return Invalid("The support email must be one email address, for example help@example.com.")
		}
	}
	if plans && l.PrivacyURL == "" {
		return Invalid("The privacy policy cannot be empty: a server that sells plans must have one.")
	}
	for name, address := range map[string]string{"privacy policy": l.PrivacyURL, "status page": l.StatusURL} {
		if address == "" {
			continue
		}
		if u, err := url.Parse(address); err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || len(address) > maxLength {
			return Invalid("The address of the " + name + " must start with https:// and have no password.")
		}
	}
	return nil
}

// Read is what an admin set; nothing is set at first.
func Read(ctx context.Context, q serversettings.Queryer) (Links, error) {
	l, _, _, err := serversettings.Get[Links](ctx, q, setting)
	return l, err
}

// Save sets all of them for admin. plans: this server sells plans and may not go without a privacy policy.
func Save(ctx context.Context, store *db.DB, plans bool, admin string, in Links) (Links, error) {
	in = Links{SupportEmail: strings.TrimSpace(in.SupportEmail), PrivacyURL: strings.TrimSpace(in.PrivacyURL), StatusURL: strings.TrimSpace(in.StatusURL)}
	if err := in.check(plans); err != nil {
		return Links{}, err
	}
	return in, store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('links',0))`); err != nil {
			return err
		}
		before, err := Read(ctx, tx)
		if err != nil {
			return err
		}
		if err = serversettings.SetTx(ctx, tx, setting, in, nil, admin); err != nil {
			return err
		}
		var changes []audit.Change
		for _, c := range []audit.Change{
			{Field: "support_email", Before: before.SupportEmail, After: in.SupportEmail},
			{Field: "privacy_url", Before: before.PrivacyURL, After: in.PrivacyURL},
			{Field: "status_url", Before: before.StatusURL, After: in.StatusURL},
		} {
			if c.Before != c.After {
				changes = append(changes, c)
			}
		}
		return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: admin, ActorType: audit.ActorAdmin, EventType: "links.changed",
			ResourceType: "links", ResourceID: "links", Changes: changes})
	})
}
