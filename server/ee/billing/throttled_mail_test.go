package billing

import (
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
)

func TestThrottledMailUsesTheSharedLayout(t *testing.T) {
	url := "https://console.example.test/billing"
	m := throttledMessage(mailtest.Policy, "owner@example.test", "Acme", "1 Mbit/s", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), url, true)
	mailtest.Check(t, "bandwidth-throttled", m, url, "returns on 1 December 2026,")
	admin := throttledMessage(mailtest.Policy, "admin@example.test", "Acme", "1 Mbit/s", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), url, false)
	mailtest.Check(t, "bandwidth-throttled-admin", admin, "", "Ask the owner or a billing admin")
}
