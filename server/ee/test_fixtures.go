package ee

import (
	"fmt"

	"github.com/pinksaucepasta/paperboat/server/ee/testfixtures"
	"github.com/pinksaucepasta/paperboat/server/internal/app"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// newTestFixtures builds the final re-check runner's scoped surface. Its DNS records are made at the server's own DNS company,
// confined to the configured test domain.
func newTestFixtures(cfg config.Config, store *db.DB, auditWriter *audit.Writer) (*testfixtures.Service, error) {
	fixtures := testfixtures.Config{DB: store, Audit: auditWriter, Token: cfg.Secrets.TestFixturesToken, Domain: cfg.TestFixtures.Domain}
	if cfg.UsesDNS() {
		records, err := app.NewDNSRecords(store, cfg)
		if err != nil {
			return nil, fmt.Errorf("configure test fixtures: %w", err)
		}
		fixtures.DNS = records
	}
	service, err := testfixtures.New(fixtures)
	if err != nil {
		return nil, fmt.Errorf("configure test fixtures: %w", err)
	}
	return service, nil
}
