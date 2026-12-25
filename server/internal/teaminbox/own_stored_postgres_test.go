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
	if err != nil || len(page.Transfers) != 1 || page.Transfers[0].SenderAccount != f.sender {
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
