package operatoractions

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
)

func TestBanAndBlockMailsUseTheSharedLayout(t *testing.T) {
	mailtest.Check(t, "account-banned", bannedMessage(mailtest.Policy, "contact@mail.example.test", "person@example.test", "Your account", "spam <b>relay</b>", "ban_123", false), "", "Terms of Service or the Acceptable Use Policy")
	mailtest.Check(t, "team-banned", bannedTeamMessage(mailtest.Policy, "contact@mail.example.test", "person@example.test", "your team acme", "spam <b>relay</b>", "ban_123", false), "", "Terms of Service or the Acceptable Use Policy")
	mailtest.Check(t, "publication-disabled", blockedMessage(mailtest.Policy, "contact@mail.example.test", "person@example.test", "app.example.test", "phishing", "abuse_1", false, false), "", "acceptable use policy")

	for name, msg := range map[string]struct {
		html, text string
	}{
		"account-banned-own": func() struct{ html, text string } {
			m := bannedMessage(mailtest.Policy, "contact@mail.example.test", "person@example.test", "your account", "spam", "ban_123", true)
			mailtest.Check(t, "account-banned-own", m, "", "Paperboat banned your account. Sign-in sessions", "Reason: spam.")
			return struct{ html, text string }{m.HTML, m.Text}
		}(),
		"team-banned-own": func() struct{ html, text string } {
			m := bannedTeamMessage(mailtest.Policy, "contact@mail.example.test", "person@example.test", "your team acme", "spam", "ban_123", true)
			mailtest.Check(t, "team-banned-own", m, "", "Paperboat banned your team acme. Sign-in sessions", "Reason: spam.")
			return struct{ html, text string }{m.HTML, m.Text}
		}(),
		"publication-disabled-own": func() struct{ html, text string } {
			m := blockedMessage(mailtest.Policy, "contact@mail.example.test", "person@example.test", "app.example.test", "phishing", "abuse_1", false, true)
			mailtest.Check(t, "publication-disabled-own", m, "", "This address was disabled. Visitors now see a notice instead of your app.", "Reason: phishing")
			return struct{ html, text string }{m.HTML, m.Text}
		}(),
	} {
		both := strings.ToLower(msg.html + msg.text)
		if strings.Contains(both, "terms of service") || strings.Contains(both, "acceptable use policy") {
			t.Errorf("%s still mentions cloud terms or policy", name)
		}
	}
}
