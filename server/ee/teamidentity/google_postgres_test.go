package teamidentity

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/ee/settings"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// fakeGoogle answers two per page, and only questions and with answers that fit Google's own description.
type fakeGoogle struct {
	t       *testing.T
	says    googleDescription
	mu      sync.Mutex
	domain  string
	users   []map[string]any
	groups  []map[string]any
	members map[string][]string
	refuse  func(r *http.Request) (int, string) // 0: answer
	asked   []string
}

func (g *fakeGoogle) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if g.refuse != nil {
		if status, body := g.refuse(r); status != 0 {
			w.WriteHeader(status)
			fmt.Fprint(w, body)
			return
		}
	}
	if r.URL.Path == "/token" {
		fmt.Fprint(w, `{"access_token":"t","token_type":"Bearer","expires_in":3600}`)
		return
	}
	g.asked = append(g.asked, r.URL.Path)
	if r.Header.Get("Authorization") != "Bearer t" {
		w.WriteHeader(401)
		return
	}
	method, err := g.says.method(r, googleScopes)
	if err != nil {
		g.t.Error(err)
		w.WriteHeader(400)
		return
	}
	name := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
	var list []map[string]any
	switch name {
	case "users":
		list = g.users
	case "groups":
		list = g.groups
	case "members":
		if r.URL.Query().Get("includeDerivedMembership") != "true" {
			w.WriteHeader(400)
			return
		}
		for _, id := range g.members[strings.Split(r.URL.Path, "/")[5]] {
			list = append(list, map[string]any{"id": id, "type": "USER"})
		}
		list = append(list, map[string]any{"id": "nested", "type": "GROUP"})
	}
	if name != "members" && r.URL.Query().Get("domain") != g.domain {
		list = nil
	}
	from := 0
	fmt.Sscan(r.URL.Query().Get("pageToken"), &from)
	out := map[string]any{name: list[min(from, len(list)):min(from+2, len(list))]}
	if from+2 < len(list) {
		out["nextPageToken"] = fmt.Sprint(from + 2)
	}
	raw, _ := json.Marshal(out)
	var plain map[string]any
	_ = json.Unmarshal(raw, &plain)
	if plain[name] == nil {
		delete(plain, name)
	}
	if err = g.says.answers(method.Response.Ref, plain); err == nil {
		plain, err = g.says.asked(method, r.URL.Query().Get("fields"), plain)
	}
	if err != nil {
		g.t.Error(err)
	}
	_ = json.NewEncoder(w).Encode(plain)
}

func googleKeyFile(t *testing.T) string {
	t.Helper()
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]string{"type": "service_account", "client_email": "reader@project.iam.example.test", "private_key_id": "1",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "token_uri": "https://attacker.example.test/token"})
	return string(raw)
}

// googleFixture is a team whose people p1 to p6 are in Google's group eng.
func googleFixture(t *testing.T) (*scimFixture, *fakeGoogle) {
	f := newSCIMFixture(t, testStore(t), "google")
	f.s.ConfigureCompany(Company{EncryptionKey: companyKey})
	g := &fakeGoogle{t: t, says: readGoogleDescription(t), domain: f.domain, members: map[string][]string{}, groups: []map[string]any{{"id": "g1", "email": "eng@" + f.domain}, {"id": "g2", "email": "ops@" + f.domain}, {"id": "g3", "email": "x@elsewhere.test"}}}
	for i := range 6 {
		id := fmt.Sprintf("p%d", i+1)
		f.connected(id+f.x, id+"@"+f.domain)
		g.users = append(g.users, map[string]any{"id": id, "primaryEmail": strings.ToUpper(id) + "@" + f.domain})
		g.members["g1"] = append(g.members["g1"], id)
	}
	server := httptest.NewTLSServer(g)
	t.Cleanup(server.Close)
	f.s.ConfigureGoogle(Google{GoogleDirectory: settings.GoogleDirectory{BaseURL: server.URL, TokenURL: server.URL + "/token"}, HTTP: server.Client()})
	return f, g
}

func (f *scimFixture) read() {
	f.t.Helper()
	f.exec(`UPDATE paperboat.team_google_directory SET due_at=now()-interval '1 second' WHERE team_id=$1`, f.team)
	if err := f.s.ReadGoogle(context.Background()); err != nil {
		f.t.Fatal(err)
	}
	f.tick()
}

// tick runs the sync as the worker does, which waits where a Google read has to come first.
func (f *scimFixture) tick() {
	f.t.Helper()
	for range 20 {
		if err := f.s.syncSCIM(context.Background()); err != nil {
			f.t.Fatal(err)
		}
		if f.count(`SELECT count(*) FROM paperboat.team_scim WHERE team_id=$1 AND revision<>synced_revision AND retry_after IS NULL`, f.team) == 0 {
			return
		}
	}
}

func (f *scimFixture) brought() int {
	return f.count(`SELECT count(*) FROM paperboat.team_members WHERE team_id=$1 AND active AND directory_user_id IS NOT NULL`, f.team)
}

func TestPostgresGoogleBringsPeopleOfMappedGroups(t *testing.T) {
	f, g := googleFixture(t)
	ctx := context.Background()
	key := googleKeyFile(t)
	if _, err := f.s.SaveGoogle(ctx, f.owner, f.team, key); !errors.Is(err, ErrSCIMOn) {
		t.Fatalf("beside SCIM: %v", err)
	}
	if _, err := f.s.StopSCIM(ctx, f.owner, f.team); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "{}", `{"type":"authorized_user"}`, strings.Replace(key, "BEGIN", "BEGUN", 1)} {
		if _, err := f.s.SaveGoogle(ctx, f.owner, f.team, bad); !errors.Is(err, ErrGoogleKey) {
			t.Fatalf("%.30q: %v", bad, err)
		}
	}
	var refused *GoogleRefused
	g.refuse = func(r *http.Request) (int, string) {
		if strings.HasSuffix(r.URL.Path, "/groups") {
			return 403, `{"error":{"message":"Not Authorized to access this resource/API","errors":[{"reason":"forbidden"}]}}`
		}
		return 0, ""
	}
	if _, err := f.s.SaveGoogle(ctx, f.owner, f.team, key); !errors.As(err, &refused) || !strings.Contains(refused.Reason, "Not Authorized") {
		t.Fatalf("a missing right: %v", err)
	}
	g.refuse = nil
	st, err := f.s.SaveGoogle(ctx, f.owner, f.team, key)
	if err != nil || st.Directory.Source != SourceGoogle || !st.Directory.MappedOnly || st.Directory.Google.ReadAt != nil {
		t.Fatalf("%+v %v", st.Directory, err)
	}
	if n := f.count(`SELECT count(*) FROM paperboat.team_google_directory WHERE team_id=$1 AND position(convert_to('PRIVATE KEY','UTF8') in key_cipher)>0`, f.team); n != 0 {
		t.Fatal("the key is stored open")
	}
	if _, err = f.s.CreateSCIMToken(ctx, f.owner, f.team); !errors.Is(err, ErrGoogleOn) {
		t.Fatalf("SCIM beside Google: %v", err)
	}
	f.read()
	if st, err = f.s.Status(ctx, f.owner, f.team); err != nil || len(st.Directory.Groups) != 2 || st.Directory.Groups[0].Name != "eng@"+f.domain || st.Directory.Google.ReadAt == nil || f.brought() != 0 {
		t.Fatalf("%+v %v", st.Directory, err)
	}
	for _, path := range g.asked {
		if strings.HasSuffix(path, "/members") {
			t.Fatal("the members of a group nobody mapped were read")
		}
	}
	// Mapped: nothing happens before its members are read.
	if _, err = f.s.UpdateDirectory(ctx, f.owner, f.team, DirectorySettings{GroupRoles: map[string]string{"ggl_g1": "auditor"}}); err != nil {
		t.Fatal(err)
	}
	f.tick()
	if f.brought() != 0 {
		t.Fatal("somebody joined before the read")
	}
	f.read()
	if f.brought() != 6 || f.role("p1"+f.x) != "auditor" {
		t.Fatalf("%d people, p1 is %q", f.brought(), f.role("p1"+f.x))
	}

	// A failed, a half and an empty answer remove nobody; the admins see why.
	users := g.users
	for what, fail := range map[string]func(r *http.Request) (int, string){
		"refused": func(*http.Request) (int, string) {
			return 403, `{"error":{"message":"The caller does not have permission"}}`
		},
		"too busy": func(*http.Request) (int, string) {
			return 403, `{"error":{"message":"Quota","errors":[{"reason":"rateLimitExceeded"}]}}`
		},
		"half": func(r *http.Request) (int, string) {
			if r.URL.Query().Get("pageToken") == "4" {
				return 500, ""
			}
			return 0, ""
		},
		"empty": func(r *http.Request) (int, string) {
			if strings.HasSuffix(r.URL.Path, "/users") {
				return 200, `{}`
			}
			return 0, ""
		},
		"key gone": func(r *http.Request) (int, string) {
			if r.URL.Path == "/token" {
				return 400, `{"error":"invalid_grant"}`
			}
			return 0, ""
		},
	} {
		g.refuse = fail
		f.read()
		if st, err = f.s.Status(ctx, f.owner, f.team); err != nil || st.Directory.Error == "" || f.brought() != 6 {
			t.Fatalf("%s: %q, %d people, %v", what, st.Directory.Error, f.brought(), err)
		}
	}
	broken := func() int {
		return f.count(`SELECT count(*) FROM paperboat.team_company_failures WHERE team_id=$1 AND source='directory'`, f.team)
	}
	if f.sync(); broken() != 1 {
		t.Fatal("a sync of what Google said earlier ended Google's refusal")
	}
	g.refuse = nil
	if f.read(); broken() != 0 {
		t.Fatal("Google answers again and still counts as broken")
	}

	// One suspended: out at the next read. Back: in again.
	users[0]["suspended"] = true
	f.exec(`INSERT INTO paperboat.team_invitations(invitation_id,team_id,recipient_email,created_by,expires_at,role) SELECT 'google_'||u.id,u.team_id,u.email,$2,now()+interval '1 day','member' FROM paperboat.team_scim_users u WHERE u.team_id=$1 AND u.id IN ('ggl_p1','ggl_p2')`, f.team, f.owner)
	f.read()
	if n := f.count(`SELECT count(*) FROM paperboat.team_invitations WHERE team_id=$1 AND invitation_id IN ('google_ggl_p1','google_ggl_p2') AND cancelled_at IS NULL`, f.team); n != 1 {
		t.Fatalf("%d of two invitations are open after one was suspended", n)
	}
	f.exec(`DELETE FROM paperboat.team_invitations WHERE team_id=$1 AND invitation_id LIKE 'google_%'`, f.team)
	if f.brought() != 5 || f.role("p1"+f.x) != "" {
		t.Fatalf("%d people after one was suspended", f.brought())
	}
	users[0]["suspended"] = false
	f.read()
	if f.brought() != 6 {
		t.Fatalf("%d people after they came back", f.brought())
	}

	// More than half at once waits for a yes, or for a read that says otherwise.
	g.members["g1"] = []string{"p1"}
	f.read()
	if st, err = f.s.Status(ctx, f.owner, f.team); err != nil || st.Directory.Google.Held != 5 || f.brought() != 6 {
		t.Fatalf("held: %+v %v, %d people", st.Directory.Google, err, f.brought())
	}
	if bell, _ := told(f.count, f.owner, "Directory sync waits"); bell != 1 {
		t.Fatalf("%d notices", bell)
	}
	// The yes was for five.
	if _, err = f.s.ReadGoogleNow(ctx, f.owner, f.team, true); err != nil {
		t.Fatal(err)
	}
	g.members["g1"] = nil
	f.read()
	if st, err = f.s.Status(ctx, f.owner, f.team); err != nil || st.Directory.Google.Held != 6 || f.brought() != 6 {
		t.Fatalf("six after a yes to five: %+v %v, %d people", st.Directory.Google, err, f.brought())
	}
	if bell, _ := told(f.count, f.owner, "Directory sync waits"); bell != 2 {
		t.Fatalf("%d notices", bell)
	}
	g.members["g1"] = []string{"p1", "p2", "p3", "p4", "p5"}
	f.read()
	if st, err = f.s.Status(ctx, f.owner, f.team); err != nil || st.Directory.Google.Held != 0 || f.brought() != 5 {
		t.Fatalf("one left: %+v %v, %d people", st.Directory.Google, err, f.brought())
	}
	g.members["g1"] = nil
	f.read()
	if _, err = f.s.ReadGoogleNow(ctx, f.owner, f.team, true); err != nil {
		t.Fatal(err)
	}
	// "Sync now" before that read ran takes no yes back.
	if _, err = f.s.ReadGoogleNow(ctx, f.owner, f.team, false); err != nil {
		t.Fatal(err)
	}
	f.read()
	if f.brought() != 0 {
		t.Fatalf("%d people after the yes", f.brought())
	}
}

// Who was invited by hand and is in no mapped group leaves too when Google suspends or deletes them, by the rule for many at once.
func TestPostgresGoogleTakesOutWhoWasNeverLinked(t *testing.T) {
	f, g := googleFixture(t)
	ctx := context.Background()
	if _, err := f.s.StopSCIM(ctx, f.owner, f.team); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SaveGoogle(ctx, f.owner, f.team, googleKeyFile(t)); err != nil {
		t.Fatal(err)
	}
	g.members["g1"] = nil
	for i := range 6 {
		f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, f.team, fmt.Sprintf("p%d%s", i+1, f.x))
	}
	stranger := "stranger_" + f.x
	f.person(stranger, "stranger@else.test")
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, f.team, stranger)
	here := func() int {
		return f.count(`SELECT count(*) FROM paperboat.team_members WHERE team_id=$1 AND active AND account_id<>$2`, f.team, f.owner)
	}
	if f.read(); here() != 7 || f.brought() != 0 {
		t.Fatalf("%d are here, %d linked", here(), f.brought())
	}
	users := g.users
	users[0]["suspended"] = true
	if f.read(); here() != 6 || f.role("p1"+f.x) != "" || f.logged("directory.member_removed", "p1"+f.x, reasonDeactivated) != 1 {
		t.Fatalf("one suspended: %d are here", here())
	}
	// All the others gone at once: five, which an admin has to confirm.
	g.users = users[:1]
	f.read()
	if st, err := f.s.Status(ctx, f.owner, f.team); err != nil || st.Directory.Google.Held != 5 || here() != 6 {
		t.Fatalf("held: %+v %v, %d are here", st.Directory.Google, err, here())
	}
	if _, err := f.s.ReadGoogleNow(ctx, f.owner, f.team, true); err != nil {
		t.Fatal(err)
	}
	if f.read(); here() != 1 || f.role(stranger) == "" {
		t.Fatalf("after the yes: %d are here", here())
	}
}

// A domain that the team gave up is not read any more, which turns nobody of it off.
func TestPostgresGoogleKeepsPeopleOfADomainTheTeamGaveUp(t *testing.T) {
	f, _ := googleFixture(t)
	ctx := context.Background()
	if _, err := f.s.StopSCIM(ctx, f.owner, f.team); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SaveGoogle(ctx, f.owner, f.team, googleKeyFile(t)); err != nil {
		t.Fatal(err)
	}
	f.read()
	old, email := "old_"+f.x, "old@old"+f.domain
	f.person(old, email)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, f.team, old)
	f.exec(`INSERT INTO paperboat.team_scim_users(team_id,id,user_name,email,active,attributes) VALUES($1,'ggl_old','ggl_old',$2,true,'{}')`, f.team, email)
	f.read()
	if f.role(old) != "member" || f.count(`SELECT count(*) FROM paperboat.team_scim_users WHERE team_id=$1 AND id='ggl_old'`, f.team) != 0 {
		t.Fatalf("role %q", f.role(old))
	}
	if err := f.joins(old); err != nil {
		t.Fatalf("they join: %v", err)
	}
}

// joins is what joining on first sign-in says to account.
func (f *scimFixture) joins(account string) (err error) {
	f.t.Helper()
	f.exec(`UPDATE paperboat.teams SET sso_jit=true,directory_mapped_only=false WHERE team_id=$1`, f.team)
	_ = f.store.InTx(context.Background(), func(ctx context.Context, tx *db.Tx) error {
		_, err = joinsAsTx(ctx, tx, f.team, account)
		return nil
	})
	return err
}

// Who is gone from Google does not join by signing in, at once or a while after they were suspended, until Google has them again.
func TestPostgresGoogleDeletedDoesNotJoinAgain(t *testing.T) {
	f, g := googleFixture(t)
	ctx := context.Background()
	if _, err := f.s.StopSCIM(ctx, f.owner, f.team); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SaveGoogle(ctx, f.owner, f.team, googleKeyFile(t)); err != nil {
		t.Fatal(err)
	}
	f.read()
	users := g.users
	users[0]["suspended"] = true
	f.read()
	g.users = users[2:]
	f.read()
	for _, who := range []string{"p1", "p2"} {
		if err := f.joins(who + f.x); !errors.Is(err, ErrAccessOff) {
			t.Fatalf("%s is gone: %v", who, err)
		}
	}
	users[0]["suspended"] = false
	g.users = users
	f.read()
	for _, who := range []string{"p1", "p2"} {
		if err := f.joins(who + f.x); err != nil {
			t.Fatalf("%s is there again: %v", who, err)
		}
	}
}
