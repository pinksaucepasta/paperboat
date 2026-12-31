package teaminbox

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/teambucket"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

// Files for one's own offline machine wait in the personal workspace's storage and arrive without any approval.
func TestPostgresStoredForOneselfWhileOffline(t *testing.T) {
	f := newStoredFixture(t)
	mine := "own_" + f.destination
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,observed_capabilities)
 VALUES($1,$2,$3,'linux','amd64','/workspace','offline','occupied',false,ARRAY['file_receive'],ARRAY['file_receive'])`, mine, f.sender, "env_"+mine)
	host, err := hybridkemtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO paperboat.environment_vault_hosts(machine_id,account_id,installation_generation,host_key_generation,host_public) VALUES($1,$2,1,1,$3)`, mine, f.sender, host.Public)
	in := f.input()
	in.DestinationMachineID = mine

	// No storage for the personal workspace (a server with plans): the files wait on the machine they are sent from.
	f.s.SetBuckets(teambucket.New(f.db, "test-bucket-custody-key"))
	live := in
	live.SealedManifest = nil
	if list, err := f.s.Holders(f.ctx, f.sender, f.source, mine); err != nil || list.Stored {
		t.Fatalf("who keeps it without storage = %+v, %v", list, err)
	}
	if _, err := f.s.Create(f.ctx, live); !errors.Is(err, ErrSendModeChanged) {
		t.Fatalf("own offline send without storage = %v", err)
	}

	f.s.SetBuckets(f.b)
	// As the server's storage names the folder.
	if err := f.db.SQL().QueryRowContext(f.ctx, `SELECT rtrim(paperboat.workspace_folder($1), '/')`, recording.PersonalScope(f.sender)).Scan(&f.b.prefix); err != nil {
		t.Fatal(err)
	}
	mode, err := f.s.SendMode(f.ctx, f.sender, f.source, mine, "")
	if err != nil || mode.Own || !mode.Stored || mode.HostKeys[mine] == nil {
		t.Fatalf("send mode = %+v, %v", mode, err)
	}
	if list, err := f.s.Holders(f.ctx, f.sender, f.source, mine); err != nil || !list.Stored || len(list.Holders) != 0 {
		t.Fatalf("who keeps it with storage = %+v, %v", list, err)
	}
	if _, err := f.s.Create(f.ctx, live); !errors.Is(err, ErrSendModeChanged) {
		t.Fatalf("a live send to an offline machine with storage = %v", err)
	}
	r, err := f.s.Create(f.ctx, in)
	if err != nil || !r.Stored || r.Status != "approved" || r.RecipientAccount != f.sender || r.TeamID != recording.PersonalScope(f.sender) {
		t.Fatalf("create = %+v, %v", r, err)
	}
	metadata := f.metadata()
	metadata.SealedKeys = map[string][]byte{mine: metadata.SealedKeys[f.destination]}
	if err := f.s.PutStored(f.ctx, f.sender, r.RequestID, metadata); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.StoredUploadURLs(f.ctx, f.sender, r.RequestID, wire.Range{First: 0, Count: 1}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.StoredUploaded(f.ctx, f.sender, r.RequestID); err != nil {
		t.Fatal(err)
	}
	// The sweeper keeps it: it is authorized without a team.
	if err := f.s.PruneStored(f.ctx); err != nil {
		t.Fatal(err)
	}
	page, err := f.s.StoredDeliverable(f.ctx, mine)
	if err != nil || len(page.Transfers) != 1 || page.Transfers[0].SenderAccount != f.sender || page.Transfers[0].SenderName == "" {
		t.Fatalf("deliverable = %+v, %v", page, err)
	}
	if _, err := f.s.StoredDownloadURLs(f.ctx, f.destination, r.RequestID, wire.Range{First: 0, Count: 1}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another account's machine got the files: %v", err)
	}
	if _, err := f.s.StoredDownloadURLs(f.ctx, mine, r.RequestID, wire.Range{First: 0, Count: 1}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.StoredReceived(f.ctx, mine, r.RequestID, r.ManifestDigest); err != nil {
		t.Fatal(err)
	}
	if len(f.b.deleted) == 0 {
		t.Fatal("received files stayed in storage")
	}
	// A waiting send removed with its files still there leaves a note of its folder.
	second := f.input()
	second.DestinationMachineID = mine
	gone, err := f.s.Create(f.ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	f.exec(`DELETE FROM paperboat.team_inbox_requests WHERE request_id=$1`, gone.RequestID)
	var noted bool
	if err := f.db.SQL().QueryRowContext(f.ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.storage_cleanup WHERE prefix = $1 || '/v1/files/' || $2 || '/')`, f.b.prefix, gone.RequestID).Scan(&noted); err != nil || !noted {
		t.Fatal("no cleanup note for the removed send", err)
	}
}

// A phone session bound to a computer (user_machine_id set) is not an app source for stored personal sends.
func TestPostgresStoredRejectsPhoneSessionBoundToMachine(t *testing.T) {
	f := newStoredFixture(t)
	mine := "own_" + f.destination
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,observed_capabilities)
 VALUES($1,$2,$3,'linux','amd64','/workspace','offline','occupied',false,ARRAY['file_receive'],ARRAY['file_receive'])`, mine, f.sender, "env_"+mine)
	host, err := hybridkemtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO paperboat.environment_vault_hosts(machine_id,account_id,installation_generation,host_key_generation,host_public) VALUES($1,$2,1,1,$3)`, mine, f.sender, host.Public)
	if err := f.db.SQL().QueryRowContext(f.ctx, `SELECT rtrim(paperboat.workspace_folder($1), '/')`, recording.PersonalScope(f.sender)).Scan(&f.b.prefix); err != nil {
		t.Fatal(err)
	}
	session, phone := "app_bound_"+f.sender, "machine_app_bound_"+f.sender
	f.exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at)
 VALUES($1,$2,'paperboat','Phone','app','android','{machines:connect}','active',now(),now())`, session, f.sender)
	f.exec(`INSERT INTO paperboat.phones(id,user_id,installation_hash,session_id,name,os,created_at) VALUES($1,$2,$3,$3,'Phone','android',now())`, phone, f.sender, session)
	in := f.input()
	in.DestinationMachineID = mine
	r, err := f.s.Create(f.ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	metadata := f.metadata()
	metadata.SealedKeys = map[string][]byte{mine: metadata.SealedKeys[f.destination]}
	if err := f.s.PutStored(f.ctx, f.sender, r.RequestID, metadata); err != nil {
		t.Fatal(err)
	}
	if err := f.s.StoredUploaded(f.ctx, f.sender, r.RequestID); err != nil {
		t.Fatal(err)
	}
	// Point the stored send at an unbound phone session: storedParties authorizes it while user_machine_id IS NULL.
	f.exec(`UPDATE paperboat.team_inbox_requests SET source_machine_id=$2 WHERE request_id=$1`, r.RequestID, phone)
	page, err := f.s.StoredDeliverable(f.ctx, mine)
	if err != nil || len(page.Transfers) != 1 {
		t.Fatalf("stored send from unbound phone session should be deliverable: %+v, %v", page, err)
	}
	// Bind the session to a machine after upload; storedParties must no longer authorize it.
	f.exec(`UPDATE paperboat.cli_client_sessions SET user_machine_id=$2 WHERE id=$1`, session, f.source)
	page, err = f.s.StoredDeliverable(f.ctx, mine)
	if err != nil || len(page.Transfers) != 0 {
		t.Fatalf("stored send from phone session bound to machine remained deliverable: %+v, %v", page, err)
	}
	if err := f.s.PruneStored(f.ctx); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := f.db.SQL().QueryRowContext(f.ctx, `SELECT status FROM paperboat.team_inbox_requests WHERE request_id=$1`, r.RequestID).Scan(&status); err != nil || status != "revoked" {
		t.Fatalf("status=%q err=%v, want revoked", status, err)
	}
}
