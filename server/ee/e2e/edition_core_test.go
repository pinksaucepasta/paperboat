//go:build coreedition

package e2e

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/app"
)

const coreEdition = true

func edition() app.Edition { return app.Edition{} }

// TestE2ECoreEdition runs the server built without the rest of server/ee, with no plan, seat or subscription anywhere in the
// database, and does what a person who hosts it does: adds machines, runs commands, opens terminals, sends files, opens public
// and TCP/UDP tunnels, and shares a machine with a team of two. tools/check_server_core.py checks that this build has no ee code.
// Its two people sign up as they would on a new server (signUpAsPeopleDo); no account is written into the database.
//
// Prior art: Coder runs its browser tests on the server without its enterprise part on every change (.github/workflows/ci.yaml
// test-e2e, premium: false) and refuses an import of it (scripts/check_enterprise_imports.sh); Documenso without billing answers
// every limit from SELFHOSTED_PLAN_LIMITS (packages/ee/server-only/limits/server.ts).
func TestE2ECoreEdition(t *testing.T) {
	e := startE2E(t, []string{"e2e-a", "e2e-b", "e2e-t", "e2e-d"})
	e.setupTeam()
	e.assertAll("core alone")
	e.step("server restart (deploy)", e.restartServer)
	e.assertAll("core after a restart")
}
