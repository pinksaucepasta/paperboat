package usermachines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/devicetype"
)

func deviceTypeFixture(t *testing.T, store *db.DB, userID, suffix string) {
	t.Helper()
	ctx := context.Background()
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$2,$3,'active')`, userID, "workos_"+userID, userID+"@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machine_entitlements (id,user_id,provider_subscription_id,product_code,state,seat_quantity,allowance_bytes,current_period_start,current_period_end) VALUES ($1,$2,$3,'connected-test','active',2,1048576,now()-interval '1 hour',now()+interval '1 hour')`, "ume_"+userID, userID, "sub_"+userID); err != nil {
		t.Fatal(err)
	}
}

func deviceTypeService(t *testing.T, store *db.DB) *Service {
	t.Helper()
	service := New(store, audit.NewWriter(store), Policy{PairingLifetime: 10 * time.Minute, AllowedPlatforms: []string{"linux"}}, testSeatAuthorizer{})
	service.ConfigureInstallationEncryption("device-type-key")
	service.ConfigureMachineControl(nil, "https://api.paperboat.test")
	service.ConfigureHelperEnrollment(func(context.Context, string, string, string, time.Duration) (HelperEnrollmentGrant, error) {
		id := fmt.Sprint(time.Now().UnixNano())
		return HelperEnrollmentGrant{EnrollmentID: "henr_devtype_" + id, HelperID: "helper_devtype_" + id, Credential: "devtype-credential", ExpiresAt: time.Now().UTC().Add(10 * time.Minute)}, nil
	})
	if err := service.ConfigureRuntimeRoute("runtime.example.test", 38080); err != nil {
		t.Fatal(err)
	}
	return service
}

// The detected type comes from the daemon's setup report and is refreshed by every later report; the override is the
// user's and wins; clearing it falls back to the detected type; a type this server does not list is stored as unset;
// and a user who cannot see the machine cannot set its type.
func TestDeviceTypeDetectedOverrideAndEffectivePostgres(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, outsider := "usr_devtype_owner_"+suffix, "usr_devtype_other_"+suffix
	deviceTypeFixture(t, store, owner, suffix)
	deviceTypeFixture(t, store, outsider, suffix)
	service := deviceTypeService(t, store)
	key := newIntegrationPublicIdentityKey(t)
	setup := func(reported string) UserMachine {
		t.Helper()
		m, err := service.Setup(ctx, owner, SetupInput{Alias: "studio", Platform: "linux", Architecture: "amd64", WorkspaceRoot: "/home/paperboat", PublicIdentityKey: key, DeviceType: reported, RuntimeVersions: json.RawMessage(`{"pb":"test"}`)})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	check := func(step string, m UserMachine, effective, detected string, override *string) {
		t.Helper()
		if m.DeviceType != effective || m.DeviceTypeDetected != detected || (m.DeviceTypeOverride == nil) != (override == nil) || override != nil && *m.DeviceTypeOverride != *override {
			t.Fatalf("%s: effective=%q detected=%q override=%v, want %q %q %v", step, m.DeviceType, m.DeviceTypeDetected, m.DeviceTypeOverride, effective, detected, override)
		}
	}
	windows := devicetype.Windows

	m := setup(devicetype.Laptop)
	check("first report", m, devicetype.Laptop, devicetype.Laptop, nil)

	m, err := service.SetDeviceType(ctx, owner, m.ID, devicetype.Windows)
	if err != nil {
		t.Fatal(err)
	}
	check("override set", m, devicetype.Windows, devicetype.Laptop, &windows)
	// Setting the same type again writes no second event.
	if _, err := service.SetDeviceType(ctx, owner, m.ID, devicetype.Windows); err != nil {
		t.Fatal(err)
	}
	typeChanges := func() []audit.Change {
		t.Helper()
		rows, err := store.SQL().QueryContext(ctx, `SELECT actor_type,coalesce(actor_user_id,''),result,resource_type,coalesce(changes::text,'[]')
 FROM paperboat.audit_events WHERE event_type='machine.type_changed' AND resource_id=$1 ORDER BY cursor_sequence`, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []audit.Change
		for rows.Next() {
			var actorType, actorID, result, resourceType, rawChanges string
			if err := rows.Scan(&actorType, &actorID, &result, &resourceType, &rawChanges); err != nil {
				t.Fatal(err)
			}
			var changes []audit.Change
			if err := json.Unmarshal([]byte(rawChanges), &changes); err != nil {
				t.Fatal(err)
			}
			if actorType != "user" || actorID != owner || result != "success" || resourceType != "user_machine" || len(changes) != 1 {
				t.Fatalf("machine.type_changed row = actor_type=%q actor_user_id=%q result=%q resource_type=%q changes=%+v", actorType, actorID, result, resourceType, changes)
			}
			out = append(out, changes[0])
		}
		if rows.Err() != nil {
			t.Fatal(rows.Err())
		}
		return out
	}
	if got := typeChanges(); len(got) != 1 || got[0] != (audit.Change{Field: "type", Before: "automatic", After: devicetype.Windows}) {
		t.Fatalf("machine.type_changed after set/repeat = %+v", got)
	}
	got, err := service.Get(ctx, owner, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	check("override read back", got, devicetype.Windows, devicetype.Laptop, &windows)

	// Re-running setup on the machine refreshes what was detected and leaves the user's choice alone.
	check("report after override", setup(devicetype.Server), devicetype.Windows, devicetype.Server, &windows)

	m, err = service.SetDeviceType(ctx, owner, m.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	check("override cleared", m, devicetype.Server, devicetype.Server, nil)
	var stored bool
	if err := store.SQL().QueryRowContext(ctx, `SELECT device_type_override IS NULL FROM paperboat.user_machines WHERE id=$1`, m.ID).Scan(&stored); err != nil || !stored {
		t.Fatalf("cleared override must be NULL in the row: %v %v", stored, err)
	}
	if got := typeChanges(); len(got) != 2 || got[1] != (audit.Change{Field: "type", Before: devicetype.Windows, After: "automatic"}) {
		t.Fatalf("machine.type_changed after clear = %+v", got)
	}

	if _, err := service.SetDeviceType(ctx, owner, m.ID, "quantum-toaster"); !errors.Is(err, ErrInvalidDeviceType) {
		t.Fatalf("unlisted override error = %v, want ErrInvalidDeviceType", err)
	}
	if _, err := service.SetDeviceType(ctx, outsider, m.ID, devicetype.Phone); !errors.Is(err, ErrNotFound) {
		t.Fatalf("outsider override error = %v, want ErrNotFound", err)
	}
	if got, err := service.Get(ctx, owner, m.ID); err != nil || got.DeviceTypeOverride != nil || got.DeviceType != devicetype.Server {
		t.Fatalf("a refused override changed the machine: %+v %v", got, err)
	}

	// A new machine whose daemon reports a type this server does not list is stored as unset, not refused.
	other, err := service.Setup(ctx, owner, SetupInput{Alias: "newer-daemon", Platform: "linux", Architecture: "amd64", WorkspaceRoot: "/home/paperboat", PublicIdentityKey: newIntegrationPublicIdentityKey(t), DeviceType: "quantum-toaster", RuntimeVersions: json.RawMessage(`{"pb":"test"}`)})
	if err != nil {
		t.Fatal(err)
	}
	check("unlisted report", other, "", "", nil)
	var detectedNull bool
	if err := store.SQL().QueryRowContext(ctx, `SELECT device_type_detected IS NULL FROM paperboat.user_machines WHERE id=$1`, other.ID).Scan(&detectedNull); err != nil || !detectedNull {
		t.Fatalf("unlisted report must be NULL in the row: %v %v", detectedNull, err)
	}
}

// The pairing request carries the type too: a first install (bootstrap token, which creates the machine) stores it
// on the new machine, and a later pairing of the same identity (approved by its owner) refreshes it.
func TestDeviceTypeFromPairingPostgres(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner := "usr_devtype_pair_" + suffix
	deviceTypeFixture(t, store, owner, suffix)
	service := deviceTypeService(t, store)
	key := newIntegrationPublicIdentityKey(t)
	input := PairingInput{Alias: "pi", Platform: "linux", Architecture: "arm64", WorkspaceRoot: "/home/paperboat", PublicIdentityKey: key, RuntimeVersions: json.RawMessage(`{"pb":"test"}`)}

	start, err := service.StartEnrollment(ctx, owner, "idem-devtype-"+suffix)
	if err != nil {
		t.Fatal(err)
	}
	input.EnrollmentToken, input.Verifier, input.DeviceType = start.BootstrapToken, "devtype-verifier-1-"+suffix, devicetype.RaspberryPi
	if _, err := service.CreatePairing(ctx, input); err != nil {
		t.Fatal(err)
	}
	status, err := service.Enrollment(ctx, owner, start.ID)
	if err != nil {
		t.Fatal(err)
	}
	var logged string
	if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce(activity_workspace_id,'') FROM paperboat.audit_events WHERE event_type='machine.enrollment_started' AND resource_id=$1`, start.ID).Scan(&logged); err != nil || logged != "personal:"+owner {
		t.Fatalf("adding a machine is in the log of %q (%v)", logged, err)
	}
	first, err := service.Get(ctx, owner, status.UserMachineID)
	if err != nil {
		t.Fatal(err)
	}
	if first.DeviceType != devicetype.RaspberryPi || first.DeviceTypeDetected != devicetype.RaspberryPi || first.DeviceTypeOverride != nil {
		t.Fatalf("new machine from pairing: %+v", first)
	}

	if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET state='online', online=true, observed_capabilities=configured_capabilities WHERE id=$1`, first.ID); err != nil {
		t.Fatal(err)
	}
	input.EnrollmentToken, input.Verifier, input.DeviceType = "", "devtype-verifier-2-"+suffix, devicetype.Server
	pairing, err := service.CreatePairing(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	again, err := service.Approve(ctx, owner, pairing.UserCode)
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != first.ID || again.DeviceTypeDetected != devicetype.Server {
		t.Fatalf("re-enrolled machine: id %q (was %q) detected %q, want %q", again.ID, first.ID, again.DeviceTypeDetected, devicetype.Server)
	}
}
