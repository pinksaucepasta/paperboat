package teaminbox

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

// sealForTest encrypts a file list under a throwaway key, standing in for the sender's sealed list.
func sealForTest(t *testing.T, files []wire.File) []byte {
	t.Helper()
	plain, err := json.Marshal(files)
	if err != nil {
		t.Fatal(err)
	}
	key, nonce := make([]byte, 32), make([]byte, 12)
	rand.Read(key)
	rand.Read(nonce)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	// The 32 bytes before the nonce stand for the key commitment.
	return aead.Seal(append(make([]byte, 32), nonce...), nonce, plain, nil)
}

// L12: a stored (team bucket) request never puts a file name, size or hash where the server stores, logs or returns
// it. The sender seals the list; the server keeps the sealed bytes, the count and the total only.
func TestPostgresStoredRequestHoldsNoPlaintextFileMetadata(t *testing.T) {
	f := newStoredFixture(t)
	const name = "l12-secret-plan.pdf"
	sha := strings.Repeat("5e", 32)
	if _, err := f.s.SetPolicy(f.ctx, f.recipient, Policy{Acceptance: "manual", ReceiptEmail: true}, 1); err != nil {
		t.Fatal(err)
	}

	// A teammate send without its sealed list is refused and not kept.
	refused := f.input()
	refused.SealedManifest = nil
	if _, err := f.s.Create(f.ctx, refused); !errors.Is(err, ErrSendModeChanged) {
		t.Fatalf("stored send without a sealed list: %v, want ErrSendModeChanged", err)
	}

	in := f.input()
	in.SealedManifest = sealForTest(t, []wire.File{{Basename: name, Size: 5, SHA256: sha}})
	r, err := f.s.Create(f.ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(in.SealedManifest)
	if !r.Stored || r.FileCount != 1 || r.TotalBytes != 5 || !bytes.Equal(r.SealedManifest, in.SealedManifest) || r.ManifestDigest != hex.EncodeToString(digest[:]) {
		t.Fatalf("stored create = %+v", r)
	}
	if retry, err := f.s.Create(f.ctx, in); err != nil || retry.RequestID != r.RequestID {
		t.Fatal("exact retry did not return the same request", err)
	}
	changed := in
	changed.TotalBytes = 6
	if _, err := f.s.Create(f.ctx, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("retry with another total: %v", err)
	}
	if err := f.s.PutStored(f.ctx, f.sender, r.RequestID, f.metadata()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.StoredUploadURLs(f.ctx, f.sender, r.RequestID, wire.Range{Count: 1}); err != nil {
		t.Fatal(err)
	}
	f.b.objects["stored-tests/v1/files/"+r.RequestID+"/000000.part"] = true
	if err := f.s.StoredUploaded(f.ctx, f.sender, r.RequestID); err != nil {
		t.Fatal(err)
	}

	responses := []any{r}
	for _, account := range []string{f.sender, f.recipient} {
		got, err := f.s.Get(f.ctx, account, r.RequestID)
		if err != nil || got.FileCount != 1 || got.TotalBytes != 5 || got.ManifestDigest != r.ManifestDigest {
			t.Fatalf("get as %s = %+v: %v", account, got, err)
		}
		page, err := f.s.List(f.ctx, account)
		if err != nil || len(page.Requests) != 1 || page.Requests[0].TotalBytes != 5 {
			t.Fatalf("list as %s = %+v: %v", account, page, err)
		}
		responses = append(responses, got, page)
	}
	approved, err := f.s.Decide(f.ctx, f.recipient, r.RequestID, "approved", r.DecisionGeneration, f.alternate)
	if err != nil {
		t.Fatal(err)
	}
	page, err := f.s.StoredDeliverable(f.ctx, f.alternate)
	if err != nil || len(page.Transfers) != 1 || !bytes.Equal(page.Transfers[0].SealedManifest, in.SealedManifest) || page.Transfers[0].FileCount != 1 || page.Transfers[0].TotalBytes != 5 {
		t.Fatalf("machine delivery = %+v: %v", page, err)
	}
	if _, err := f.s.StoredDownloadURLs(f.ctx, f.alternate, r.RequestID, wire.Range{Count: 1}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.StoredReceived(f.ctx, f.alternate, r.RequestID, r.ManifestDigest); err != nil {
		t.Fatal(err)
	}
	done, err := f.s.Get(f.ctx, f.sender, r.RequestID)
	if err != nil || done.Status != "completed" || done.CommittedBytes != 5 {
		t.Fatalf("stored completion = %+v: %v", done, err)
	}
	// The outbox row is due at the database's now(); the fixture clock is truncated to the second before it.
	f.now = time.Now().UTC().Add(time.Minute)
	sink := &receiptSink{}
	worker, err := NewReceiptWorker(f.s, sink, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.DeliverOne(f.ctx); err != nil || len(sink.calls) != 1 || !strings.Contains(sink.calls[0].Text, "You received 1 file from") {
		t.Fatalf("receipt = %+v: %v", sink.calls, err)
	}
	responses = append(responses, approved, page, done, sink.calls)

	for _, v := range responses {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte(name)) || bytes.Contains(raw, []byte(sha)) || bytes.Contains(raw, []byte(`"basename"`)) {
			t.Fatalf("a stored response carries plaintext file metadata: %s", raw)
		}
	}
	// Whole rows, as text: the request (including the refused attempt), its activity and its receipt.
	for _, table := range []string{"team_inbox_requests", "audit_events", "team_inbox_receipt_outbox"} {
		var leaked int
		if err := f.db.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.`+table+` x WHERE x::text LIKE '%'||$1||'%' OR x::text LIKE '%'||$2||'%'`, name, sha).Scan(&leaked); err != nil || leaked != 0 {
			t.Fatalf("%s rows holding the plaintext name or hash: %d (%v)", table, leaked, err)
		}
	}
}

func TestPostgresStoredCreateRefusesBadSealedInput(t *testing.T) {
	f := newStoredFixture(t)
	for name, tc := range map[string]struct {
		edit func(*RequestInput)
		want error
	}{
		"no sealed list":     {func(in *RequestInput) { in.SealedManifest = nil }, ErrSendModeChanged},
		"oversize sealed":    {func(in *RequestInput) { in.SealedManifest = make([]byte, wire.MaxSealedManifestBytes+1) }, ErrInvalid},
		"sealed without tag": {func(in *RequestInput) { in.SealedManifest = make([]byte, wire.SealedManifestOverhead) }, ErrInvalid},
		"no files":           {func(in *RequestInput) { in.FileCount = 0 }, ErrInvalid},
		"too many files":     {func(in *RequestInput) { in.FileCount = wire.MaxFiles + 1 }, ErrInvalid},
		"negative total":     {func(in *RequestInput) { in.TotalBytes = -1 }, ErrInvalid},
	} {
		in := f.input()
		tc.edit(&in)
		if _, err := f.s.Create(f.ctx, in); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	var limit *ManifestLimitError
	in := f.input()
	in.FileCount = wire.MaxFiles + 1
	if _, err := f.s.Create(f.ctx, in); !errors.As(err, &limit) || limit.MaxBatchFiles != wire.MaxFiles {
		t.Errorf("too many files: %v, want the %d-file limit", err, wire.MaxFiles)
	}
	own := f.input()
	own.DestinationMachineID = f.source
	if _, err := f.s.Create(f.ctx, own); !errors.Is(err, ErrSendModeChanged) {
		t.Errorf("sealed list to the sender's own machine: %v, want ErrSendModeChanged", err)
	}
	var rows int
	if err := f.db.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.team_inbox_requests WHERE sender_account=$1`, f.sender).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("refused sends left %d rows (%v)", rows, err)
	}
}

func TestPostgresStoredSendModeMatchesCreate(t *testing.T) {
	f := newStoredFixture(t)
	if mode, err := f.s.SendMode(f.ctx, f.sender, f.source, f.source, ""); err != nil || !mode.Own || len(mode.HostKeys) != 0 {
		t.Fatalf("own machine: %+v %v", mode, err)
	}
	if _, err := f.s.SendMode(f.ctx, f.recipient, f.source, f.destination, ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("another account's source: %v, want ErrForbidden", err)
	}
	f.exec(`INSERT INTO paperboat.environment_vault_hosts(machine_id,account_id,installation_generation,host_key_generation,host_public) VALUES($1,$2,1,1,$3)`, f.source, f.sender, hybridkemtest.Public(3))
	for _, files := range []bool{true, false} { // stored or live, a teammate needs the same seals
		f.b.missing = !files
		mode, err := f.s.SendMode(f.ctx, f.sender, f.source, f.destination, "")
		if err != nil || mode.Own || len(mode.HostKeys) != 2 || len(mode.HostKeys[f.source]) != hybridkem.PublicKeySize || len(mode.HostKeys[f.destination]) != hybridkem.PublicKeySize {
			t.Fatalf("teammate, storage %v: %+v %v", files, mode, err)
		}
	}
}

// A live send to a teammate is stored as the sealed list and its sealed keys: no file name or hash.
func TestPostgresLiveTeammateRequestHoldsOnlyTheSealedList(t *testing.T) {
	f := newStoredFixture(t)
	f.s.SetBuckets(nil)
	f.exec(`UPDATE paperboat.user_machines SET state='online',online=true WHERE id=$1`, f.destination)
	const name = "l12-live-plan.pdf"
	sha := strings.Repeat("6f", 32)
	sealed := sealForTest(t, []wire.File{{Basename: name, Size: 5, SHA256: sha}})
	input := func() RequestInput {
		in := f.input()
		in.SealedManifest, in.WriterPublic = sealed, f.writer
		in.SealedKeys = map[string][]byte{f.source: bytes.Repeat([]byte{1}, wire.MaxSealedKeyBytes), f.destination: bytes.Repeat([]byte{2}, wire.MaxSealedKeyBytes)}
		return in
	}
	for what, tc := range map[string]struct {
		edit func(*RequestInput)
		want error
	}{
		"a key for a third machine": {func(in *RequestInput) { in.SealedKeys[f.alternate] = []byte{1} }, ErrInvalid},
		"another writer":            {func(in *RequestInput) { in.WriterPublic = bytes.Repeat([]byte{9}, 32) }, ErrForbidden},
		"a teammate without a list": {func(in *RequestInput) { in.SealedManifest, in.SealedKeys, in.WriterPublic = nil, nil, nil }, ErrSendModeChanged},
		"a list to one's own":       {func(in *RequestInput) { in.DestinationMachineID, in.SealedKeys, in.WriterPublic = f.source, nil, nil }, ErrSendModeChanged},
	} {
		in := input()
		tc.edit(&in)
		if _, err := f.s.Create(f.ctx, in); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", what, err, tc.want)
		}
	}
	r, err := f.s.Create(f.ctx, input())
	if err != nil || r.Stored || r.FileCount != 1 || r.TotalBytes != 5 || !bytes.Equal(r.SealedManifest, sealed) {
		t.Fatalf("live teammate create = %+v: %v", r, err)
	}
	var row string
	if err := f.db.SQL().QueryRowContext(f.ctx, `SELECT x::text FROM paperboat.team_inbox_requests x WHERE request_id=$1`, r.RequestID).Scan(&row); err != nil || strings.Contains(row, name) || strings.Contains(row, sha) {
		t.Fatalf("row holds file metadata: %s (%v)", row, err)
	}
	unkeyed := input()
	unkeyed.SealedKeys, unkeyed.WriterPublic = nil, nil
	if _, err := f.s.Create(f.ctx, unkeyed); err != nil {
		t.Fatalf("a list without sealed keys: %v", err)
	}
}

// A scoped API token sends from the machine its session signed in on, to its creator's own machines with files in the
// scope: no other source, no machine or action outside, and nothing into a teammate's inbox.
func TestPostgresScopedTokenSendsOnlyWithinItsScope(t *testing.T) {
	f := newStoredFixture(t)
	inside, outside := f.source+"_in", f.source+"_out"
	for _, id := range []string{inside, outside} {
		f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,observed_capabilities)
 VALUES($1,$2,'env_'||$1,'linux','amd64','/workspace','online','occupied',true,ARRAY['file_receive'],ARRAY['file_receive'])`, id, f.sender)
	}
	token := func(name, team, machine, action string) context.Context {
		id := name + "_" + f.sender
		f.exec(`INSERT INTO paperboat.api_tokens(id,account_id,team_id,name,secret_hash,scope,expires_at) VALUES($1,$2,nullif($3,''),$4,sha256(convert_to($1::text,'UTF8')),'[{"dst":["machine:*"],"allow":["exec"]}]',now()+interval '1 day')`, id, f.sender, team, name)
		f.exec(`INSERT INTO paperboat.api_token_scope_rules(token_id,entry,target_kind,target_id,action,ports) VALUES($1,0,'machine',$2,$3,'[1,65535]')`, id, machine, action)
		f.exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at,user_machine_id,api_token_id)
 VALUES($1,$2,'paperboat','ci','server','linux','{machines:connect}','active',now(),now(),$3,$4)`, "cs_"+id, f.sender, f.source, id)
		return auth.WithScopedToken(auth.WithAPIToken(f.ctx, id), id)
	}
	files := token("files", "", inside, "files")
	exec := token("exec", "", inside, "exec")
	team := token("team", f.team, f.destination, "files")
	if mode, err := f.s.SendMode(files, f.sender, f.source, inside, ""); err != nil || !mode.Own {
		t.Fatalf("inside the scope: %+v %v", mode, err)
	}
	for _, refused := range []struct {
		what                string
		ctx                 context.Context
		source, destination string
	}{
		{"a machine outside", files, f.source, outside},
		{"a machine that does not exist", files, f.source, "machine_none"},
		{"from a machine it did not sign in on", files, outside, inside},
		{"without files", exec, f.source, inside},
		{"a teammate's machine", team, f.source, f.destination},
	} {
		if _, err := f.s.SendMode(refused.ctx, f.sender, refused.source, refused.destination, ""); !errors.Is(err, auth.ErrOutsideTokenScope) {
			t.Errorf("%s: %v, want ErrOutsideTokenScope", refused.what, err)
		}
	}
	// The answer is the send's own: the workspace of the token decides, as in getMachineForCapability.
	shared, ofTeam := f.source+"_shared", f.source+"_team"
	for id, owner := range map[string]string{shared: "", ofTeam: f.team} {
		f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,observed_capabilities,owner_team_id)
 VALUES($1,$2,'env_'||$1,'linux','amd64','/workspace','online','occupied',true,ARRAY['file_receive'],ARRAY['file_receive'],nullif($3,''))`, id, f.sender, owner)
		f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, f.team, id, f.sender)
		teamstest.SetMachineAccess(t, f.db, f.team, id, f.sender, "files")
	}
	for i, c := range []struct {
		what, team, machine string
		allowed             bool
	}{
		{"a personal token to a personal machine", "", inside, true},
		{"a personal token to a personal machine shared with a team", "", shared, true},
		{"a personal token to a team machine", "", ofTeam, false},
		{"a team token to a personal machine", f.team, inside, false},
		{"a team token to a personal machine shared with the team", f.team, shared, true},
		{"a team token to a team machine", f.team, ofTeam, true},
	} {
		_, err := f.s.SendMode(token(fmt.Sprintf("workspace%d", i), c.team, c.machine, "files"), f.sender, f.source, c.machine, "")
		if (err == nil) != c.allowed || err != nil && !errors.Is(err, auth.ErrOutsideTokenScope) {
			t.Errorf("%s: %v, want allowed %v", c.what, err, c.allowed)
		}
		_, err = f.db.Queries().GetUserMachineForCapabilityInWorkspace(f.ctx, dbsqlc.GetUserMachineForCapabilityInWorkspaceParams{ID: c.machine, UserID: f.sender, WorkspaceSet: true, WorkspaceTeamID: sql.NullString{String: c.team, Valid: c.team != ""}, Capability: "files"})
		if (err == nil) != c.allowed {
			t.Errorf("%s: the send itself: %v, want allowed %v", c.what, err, c.allowed)
		}
	}
	in := f.input()
	if _, err := f.s.Create(team, in); !errors.Is(err, auth.ErrOutsideTokenScope) {
		t.Errorf("a request to a teammate: %v", err)
	}
	var requests int
	if err := f.db.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.team_inbox_requests WHERE sender_account=$1`, f.sender).Scan(&requests); err != nil || requests != 0 {
		t.Errorf("a scoped token left %d inbox requests (%v)", requests, err)
	}
}
