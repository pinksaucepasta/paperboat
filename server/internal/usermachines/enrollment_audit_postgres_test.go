package usermachines

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// An enrollment whose audit event cannot be written fails, and leaves no pairing behind.
func TestEnrollmentFailsWhenItsAuditEventCannotBeWrittenPostgres(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner := "usr_audit_fail_" + suffix
	deviceTypeFixture(t, store, owner, suffix)
	service := deviceTypeService(t, store)
	exec := func(query string) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	name := "fail_enrollment_audit_" + suffix
	exec(fmt.Sprintf(`CREATE FUNCTION paperboat.%s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.actor_user_id='%s' AND NEW.event_type='machine.enrollment_started' THEN RAISE EXCEPTION 'forced audit failure'; END IF; RETURN NEW; END $$`, name, owner))
	t.Cleanup(func() { exec(fmt.Sprintf(`DROP FUNCTION IF EXISTS paperboat.%s() CASCADE`, name)) })
	exec(fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT ON paperboat.audit_events FOR EACH ROW EXECUTE FUNCTION paperboat.%s()`, name, name))

	if _, err := service.StartEnrollment(ctx, owner, "idem-audit-fail-"+suffix); err == nil || !strings.Contains(err.Error(), "forced audit failure") {
		t.Fatalf("enrollment with a failing audit write: %v", err)
	}
	var pairings int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.user_machine_pairings WHERE bootstrap_owner_account=$1`, owner).Scan(&pairings); err != nil || pairings != 0 {
		t.Fatalf("%d pairings left behind: %v", pairings, err)
	}
}
