package managedssh

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// The same computer enrolled again (pb reset, reinstall) gets a new machine record but keeps its
// SSH host keys. The retired record must not hold them against the new one forever.
func TestSQLRepositoryHostKeysMoveToTheMachineThatReplacedARetiredRecord(t *testing.T) {
	hostKeysMoveToTheReplacement(t, "disconnected", true)
}

// An OFFLINE record keeps its host keys and its record: it may only be cut off from Paperboat (offline until
// revoked), and host keys do not prove the same computer, since cloned images share them. Two hosted macOS runners
// from one image replaced each other's record whenever one was offline (staging 2026-11-12). The newcomer is
// refused as "in use"; a reinstall replaces explicitly (pb reset, replaces_machine_id).
func TestSQLRepositoryHostKeysStayWithAnOfflineRecordOfTheSameAccount(t *testing.T) {
	hostKeysMoveToTheReplacement(t, "offline", false)
}

// The computer paired into another account: its own revoked record in the old account must not keep
// managed SSH degraded ("host keys identical to another machine's") in the new one.
func TestSQLRepositoryHostKeysMoveToAnotherAccountFromARevokedRecord(t *testing.T) {
	hostKeysMoveToTheReplacement(t, "revoked", true)
}

func hostKeysMoveToTheReplacement(t *testing.T, retiredState string, moves bool) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run managed SSH repository integration tests")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	suffix := strings.ToLower(strings.ReplaceAll(t.Name(), "/", "_")) + strconv.FormatInt(time.Now().UnixNano(), 10)
	user, other := "reenroll_user_"+suffix, "reenroll_other_"+suffix
	oldID, newID, otherID, liveID := "reenroll_old_"+suffix, "reenroll_new_"+suffix, "reenroll_foreign_"+suffix, "reenroll_live_"+suffix
	for _, userID := range []string{user, other} {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$2,$3,'active')`, userID, "workos_"+userID, userID+"@example.test"); err != nil {
			t.Fatal(err)
		}
	}
	for _, value := range []struct{ id, userID string }{{oldID, user}, {newID, user}, {liveID, user}, {otherID, other}} {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines (id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES ($1,$2,$3,'linux','amd64','/workspace','online','occupied',true,1)`, value.id, value.userID, "env_"+value.id); err != nil {
			t.Fatal(err)
		}
	}
	repository, err := NewSQLRepository(store, audit.NewWriter(store))
	if err != nil {
		t.Fatal(err)
	}
	service, _ := NewService(repository, testCertificates)
	observe := func(operation, userID, machineID string, keys ...string) error {
		_, err := service.ObserveHost(ctx, ObserveHostRequest{OperationID: operation + suffix, UserID: userID, UserMachineID: machineID, MachineGeneration: 1, ObservationGeneration: 1, PublicKeys: keys, Now: now})
		return err
	}
	hostKey := publicLine(t, "ed25519")
	if err := observe("operation_reenroll_old", user, oldID, hostKey); err != nil {
		t.Fatal(err)
	}
	// A live machine's host keys are shared with another machine (an image cloned with its /etc/ssh keys): both own
	// them, each reached by its own name; the machine list names the other machine as a warning.
	if err := observe("operation_reenroll_live", user, liveID, hostKey); err != nil {
		t.Fatalf("a machine sharing a live machine's host keys was refused: %v", err)
	}
	conflictOf := func(machineID string) string {
		var other string
		if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce((SELECT other_machine_id FROM paperboat.machine_ssh_host_key_conflicts WHERE user_machine_id=$1),'')`, machineID).Scan(&other); err != nil {
			t.Fatal(err)
		}
		return other
	}
	// Another account's machine with the same keys (two OS users of one computer) is no conflict.
	if err := observe("operation_reenroll_foreign", other, otherID, hostKey); err != nil {
		t.Fatalf("another account could not record host keys the first account owns: %v", err)
	}
	var owners int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.machine_ssh_host_key_owners WHERE user_machine_id IN ($1,$2)`, oldID, otherID).Scan(&owners); err != nil || owners != 2 || conflictOf(otherID) != "" {
		t.Fatalf("a cross-account host key must be owned by both accounts without a conflict: owners=%d error=%v", owners, err)
	}
	if conflictOf(liveID) != oldID {
		t.Fatal("the shared host keys were not recorded for the machine list")
	}
	if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET state=$2,online=false WHERE id=$1`, oldID, retiredState); err != nil {
		t.Fatal(err)
	}
	if !moves {
		var kept int
		if err := observe("operation_reenroll_new", user, newID, hostKey); err != nil || conflictOf(newID) == "" {
			t.Fatalf("a machine sharing an offline record's host keys was refused or not warned: %v", err)
		}
		if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.user_machines WHERE id=$1 AND deleted_at IS NULL`, oldID).Scan(&kept); err != nil || kept != 1 {
			t.Fatalf("the offline record was removed (kept=%d, err=%v)", kept, err)
		}
		return
	}
	if err := observe("operation_reenroll_new", user, newID, hostKey); err != nil {
		t.Fatalf("the replacement machine could not record the host keys it now has: %v", err)
	}
	// The live machine sharing the keys is never treated as the retired record: it keeps its row and its record.
	var liveKept int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.user_machines m JOIN paperboat.machine_ssh_host_key_owners o ON o.user_machine_id=m.id WHERE m.id=$1 AND m.deleted_at IS NULL`, liveID).Scan(&liveKept); err != nil || liveKept != 1 {
		t.Fatalf("the live machine sharing the keys was removed or lost its row (kept=%d, err=%v)", liveKept, err)
	}
	if err := observe("operation_reenroll_live_again", user, liveID, hostKey); err != nil || conflictOf(liveID) != newID {
		t.Fatalf("the live machine's warning does not name the remaining machine with its keys: %q %v", conflictOf(liveID), err)
	}
	active, err := service.GetActiveHost(ctx, GetHostKeySetRequest{ActorUserID: user, UserMachineID: newID, MachineGeneration: 1})
	if err != nil || len(active.Keys) != 1 {
		t.Fatalf("active host keys of the replacement=%+v error=%v", active, err)
	}
}

// Two OS users of one computer paired to the same account share its /etc/ssh host keys: both get managed SSH
// (same live os_boot_id) with no warning. A copied disk image booted on another computer (another boot id) also gets
// managed SSH; the machine list warns that it shares the keys.
func TestSQLRepositoryHostKeysSharedByTwoOSUsersOfOneComputer(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run managed SSH repository integration tests")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	user := "cohost_user_" + suffix
	firstID, secondID, cloneID := "cohost_u1_"+suffix, "cohost_u2_"+suffix, "cohost_clone_"+suffix
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$2,$3,'active')`, user, "workos_"+user, user+"@example.test"); err != nil {
		t.Fatal(err)
	}
	for _, value := range []struct{ id, bootID string }{{firstID, "boot-a/pid:[1]"}, {secondID, "boot-a/pid:[1]"}, {cloneID, "boot-b/pid:[1]"}} {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines (id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation,os_boot_id) VALUES ($1,$2,$3,'linux','amd64','/workspace','online','occupied',true,1,$4)`, value.id, user, "env_"+value.id, value.bootID); err != nil {
			t.Fatal(err)
		}
	}
	repository, err := NewSQLRepository(store, audit.NewWriter(store))
	if err != nil {
		t.Fatal(err)
	}
	service, _ := NewService(repository, testCertificates)
	hostKey := publicLine(t, "ed25519")
	observe := func(machineID string) error {
		_, err := service.ObserveHost(ctx, ObserveHostRequest{OperationID: "operation_" + machineID, UserID: user, UserMachineID: machineID, MachineGeneration: 1, ObservationGeneration: 1, PublicKeys: []string{hostKey}, Now: now})
		return err
	}
	for _, machineID := range []string{firstID, secondID} {
		if err := observe(machineID); err != nil {
			t.Fatalf("OS user machine %s could not record the computer's host keys: %v", machineID, err)
		}
		active, err := service.GetActiveHost(ctx, GetHostKeySetRequest{ActorUserID: user, UserMachineID: machineID, MachineGeneration: 1})
		if err != nil || len(active.Keys) != 1 {
			t.Fatalf("active host keys of %s=%+v error=%v", machineID, active, err)
		}
	}
	shared := func(machineID string) string {
		var other string
		if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce((SELECT other_machine_id FROM paperboat.machine_ssh_host_key_conflicts WHERE user_machine_id=$1),'')`, machineID).Scan(&other); err != nil {
			t.Fatal(err)
		}
		return other
	}
	if shared(firstID) != "" || shared(secondID) != "" {
		t.Fatal("two OS users of one computer were warned about sharing host keys")
	}
	if err := observe(cloneID); err != nil {
		t.Fatalf("a cloned image on another computer could not record the same host keys: %v", err)
	}
	active, err := service.GetActiveHost(ctx, GetHostKeySetRequest{ActorUserID: user, UserMachineID: cloneID, MachineGeneration: 1})
	if err != nil || len(active.Keys) != 1 {
		t.Fatalf("active host keys of the clone=%+v error=%v", active, err)
	}
	if shared(cloneID) != firstID {
		t.Fatalf("the clone's shared host keys were not recorded: %q", shared(cloneID))
	}
}
