package peersessions

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
)

// A database restore rolled config_generation back, so the restored server signed generations a daemon already held
// (or lower) and the daemon refused them as stale until the counter climbed back (tailnet/authority.go Apply). The
// restore procedure now runs helper/internal/database/issuer_epoch.sql (this test runs it): the first configuration
// after it is above everything issued before the restore, so the daemon takes it, and the other restore-sensitive
// counters move with it.
func TestRestoreRaisesIssuerEpochOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	store := openMeshTestStore(t, ctx)
	s := fmt.Sprint(time.Now().UnixNano())
	account := "epoch_user_" + s
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, account); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=$1`, account)
	})
	seedMeshMachines(t, ctx, store, account, 0, 1)
	machine := account + "_m_0"
	issue := func(name string) uint64 {
		t.Helper()
		// A new service each time: the restored server starts with no memory of what it sent.
		service, err := NewNetworkService(store, meshTestSigner{}, "https://issuer.example.test")
		if err != nil {
			t.Fatal(err)
		}
		var trace configTrace
		r, err := service.configuration(ctx, NetworkConfigRequest{OperationID: "epoch_" + name + "_" + s, UserID: account, EndpointID: machine, Authority: AuthorityUntilRevoked}, &trace)
		if err != nil || r.Configuration == "" {
			t.Fatalf("%s: configuration %v", name, err)
		}
		return peernetwork.ConfigurationGeneration(r.Configuration)
	}
	raw, err := os.ReadFile("../../../helper/internal/database/issuer_epoch.sql")
	if err != nil {
		t.Fatal(err)
	}
	epochSQL := string(raw)
	// Our own cloud's script has the same statement until it moves to pbh.
	script, err := os.ReadFile("../../../deploy/pgbackrest/backup.sh")
	if err != nil {
		t.Fatal(err)
	}
	if at := strings.Index(epochSQL, "DO $$"); at < 0 || !strings.Contains(string(script), "\n"+epochSQL[at:]+"ISSUER_EPOCH\n") {
		t.Fatal("deploy/pgbackrest/backup.sh raises other counters than issuer_epoch.sql")
	}
	raise := func() {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, epochSQL); err != nil {
			t.Fatal(err)
		}
	}
	restore := func(generation uint64) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.peer_network_identities SET config_generation=$1 WHERE user_id=$2 AND endpoint_id=$3`, generation, account, machine); err != nil {
			t.Fatal(err)
		}
	}

	point := issue("point")
	issue("after1")
	held := issue("after2") // what the daemon holds when the database is restored to point
	if held <= point {
		t.Fatalf("generations did not grow: point %d, held %d", point, held)
	}

	restore(point)
	if again := issue("restored"); again > held {
		t.Fatalf("a plain restore already issued %d above the held %d; the test no longer shows the wedge", again, held)
	}

	restore(point)
	raise()
	next := issue("epoch")
	if next <= held || next < epochFloor || next > peernetwork.MaxSafeInteger {
		t.Fatalf("after the issuer epoch: generation %d, held %d", next, held)
	}

	// A second restore to the same point, later: still above everything issued under the first epoch.
	restore(point)
	time.Sleep(1100 * time.Millisecond)
	raise()
	if again := issue("epoch2"); again <= next {
		t.Fatalf("second restore issued %d, not above %d", again, next)
	}

	var setVersion, addresses, topics int64
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.managed_ssh_ca_fetches(machine_id,fetched_at,set_version) VALUES($1,now(),7)`, machine); err != nil {
		t.Fatal(err)
	}
	// What hosts are woken by (machineevents: the sum of both > what the host knows).
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.machine_topic_generations(machine_id,topic,generation) VALUES($1,'config',3) ON CONFLICT (machine_id,topic) DO UPDATE SET generation=3`, machine); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.account_topic_base(account_id,topic,generation) VALUES($1,'config',3) ON CONFLICT (account_id,topic) DO UPDATE SET generation=3`, account); err != nil {
		t.Fatal(err)
	}
	raise()
	if err := store.SQL().QueryRowContext(ctx, `SELECT (SELECT generation FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='config')
 + (SELECT generation FROM paperboat.account_topic_generations WHERE account_id=$2 AND topic='config')`, machine, account).Scan(&topics); err != nil {
		t.Fatal(err)
	}
	if topics < 2*epochFloor {
		t.Fatalf("topic generations %d were not raised to the epoch", topics)
	}
	if err := store.SQL().QueryRowContext(ctx, `SELECT set_version FROM paperboat.managed_ssh_ca_fetches WHERE machine_id=$1`, machine).Scan(&setVersion); err != nil {
		t.Fatal(err)
	}
	if setVersion < epochFloor {
		t.Fatalf("managed SSH CA set version %d was not raised to the epoch", setVersion)
	}
	if err := store.SQL().QueryRowContext(ctx, `SELECT last_value FROM paperboat.peer_network_virtual_address_seq`).Scan(&addresses); err != nil {
		t.Fatal(err)
	}
	if addresses < epochFloor {
		t.Fatalf("virtual address sequence %d was not raised to the epoch", addresses)
	}
}

// epochFloor is below every epoch base from 2026-01-02 on (86400 s × 2^20) and above any counter a test reaches.
const epochFloor = 86400 << 20
