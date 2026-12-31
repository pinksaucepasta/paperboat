package teamidentity

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

func (f *scimFixture) entries() []LogEntry {
	f.t.Helper()
	page, err := f.s.Log(context.Background(), f.owner, f.team, "", 200)
	if err != nil {
		f.t.Fatal(err)
	}
	return page.Items
}

// told is how many of the team's admins have a notice whose title starts so, in the bell and by mail.
func told(count func(string, ...any) int, account, title string) (bell, mail int) {
	return count(`SELECT count(*) FROM paperboat.announcements WHERE audience_kind='user' AND audience_value=$1 AND title LIKE $2||'%'`, account, title),
		count(`SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE mail_id LIKE '%:'||$1 AND payload::text LIKE '%'||$2||'%'`, account, title)
}

// Some providers send a password only, and some a group before its people.
func TestPostgresSCIMPasswordAndLaterPeople(t *testing.T) {
	f := newSCIMFixture(t, testStore(t), "later")
	ask := func(header string) int {
		r := httptest.NewRequest(http.MethodGet, "https://api.example.test/scim/v2/Users", nil)
		r.Header.Set("Authorization", header)
		w := httptest.NewRecorder()
		f.server.ServeHTTP(w, r)
		return w.Code
	}
	if code := ask("Basic " + base64.StdEncoding.EncodeToString([]byte("anybody:"+f.token))); code != 200 {
		t.Fatalf("the token as the password: %d", code)
	}
	if code := ask("Basic " + base64.StdEncoding.EncodeToString([]byte(f.token+":wrong"))); code != 401 {
		t.Fatalf("a wrong password: %d", code)
	}

	dora, erin := "scim_dora_"+f.x, "scim_erin_"+f.x
	f.connected(dora, "dora@"+f.domain)
	f.connected(erin, "erin@"+f.domain)
	group := f.want(201, "POST", "/Groups", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"Ops","members":[{"value":"Dora@`+f.domain+`"},{"value":"their-id-of-erin"},{"value":"gone"}]}`)["id"].(string)
	f.maps(group, "auditor")
	f.want(204, "PATCH", "/Groups/"+group, patch(`{"op":"remove","path":"members[value eq \"gone\"]"}`))
	f.user("dora@" + f.domain)
	f.want(201, "POST", "/Users", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"erin@`+f.domain+`","externalId":"their-id-of-erin","active":true}`)
	f.sync()
	if f.role(dora) != "auditor" || f.role(erin) != "auditor" {
		t.Fatalf("people named before they came: %q %q", f.role(dora), f.role(erin))
	}
	if n := f.count(`SELECT count(*) FROM paperboat.team_scim_expected WHERE team_id=$1`, f.team); n != 0 {
		t.Fatalf("%d people still expected", n)
	}
	// Taken out by the name they were put in with.
	f.want(204, "PATCH", "/Groups/"+group, patch(`{"op":"remove","path":"members[value eq \"their-id-of-erin\"]"}`))
	f.sync()
	if f.role(erin) != "member" {
		t.Fatalf("still in the group: %q", f.role(erin))
	}
}

func TestPostgresCompanyLogOfADirectory(t *testing.T) {
	f := newSCIMFixture(t, testStore(t), "log")
	id := f.user("dora@" + f.domain)
	f.want(200, "GET", "/Users/"+id, "")
	f.want(409, "POST", "/Users", oktaUser("dora@"+f.domain))
	f.want(200, "PATCH", "/Users/"+id, patch(`{"op":"replace","value":{"active":false}}`))
	f.want(204, "DELETE", "/Users/"+id, "")
	f.want(404, "GET", "/Users/"+id, "")
	var got []string
	for _, e := range f.entries() {
		if e.Source != logDirectory || e.OK != (e.Answer == "") || strings.Contains(e.Subject+e.Answer, f.token) {
			t.Fatalf("%+v", e)
		}
		got = append(got, e.Action+" "+strings.TrimSuffix(e.Subject, "@"+f.domain))
	}
	if want := []string{"user_read " + id, "user_removed dora", "user_deactivated dora", "user_created dora", "user_created dora"}; !slices.Equal(got, want) {
		t.Fatalf("%q, want %q", got, want)
	}
	page, err := f.s.Log(context.Background(), f.owner, f.team, "", 2)
	if err != nil || len(page.Items) != 2 || page.NextCursor == "" {
		t.Fatalf("%+v %v", page, err)
	}
	if page, err = f.s.Log(context.Background(), f.owner, f.team, page.NextCursor, 3); err != nil || len(page.Items) != 3 || page.NextCursor != "" {
		t.Fatalf("%+v %v", page, err)
	}
	if _, err = f.s.Log(context.Background(), "scim_stranger", f.team, "", 3); err == nil {
		t.Fatal("a stranger reads the log")
	}
	// Bounded: the oldest go.
	f.exec(`INSERT INTO paperboat.team_company_log(team_id,source,action,subject,ok,answer) SELECT $1,'directory','user_read','x',false,'' FROM generate_series(1,$2)`, f.team, maxCompanyLog+100)
	for range logTrim {
		f.s.logEntry(context.Background(), f.team, logDirectory, "user_read", "x", false, "")
	}
	if n := f.count(`SELECT count(*) FROM paperboat.team_company_log WHERE team_id=$1`, f.team); n > maxCompanyLog+logTrim {
		t.Fatalf("%d entries", n)
	}
}

func TestPostgresAdminsHearOnceOfABrokenConnectionAndOfManyLeaving(t *testing.T) {
	f := newSCIMFixture(t, testStore(t), "told")
	mail := config.Default().Mail
	mail.ConsoleOrigin = "https://console.example.test"
	f.s.ConfigureNotices(mail)
	member := "scim_plain_" + f.x
	f.person(member, "plain@"+f.domain)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, f.team, member)
	want := func(what, account, title string, n int) {
		t.Helper()
		if bell, _ := told(f.count, account, title); bell != n {
			t.Fatalf("%s: %d in the bell, want %d", what, bell, n)
		}
	}
	const title = "Directory sync stopped"
	fail := func() { f.s.failed(context.Background(), f.team, logDirectory, "Because.") }
	fail()
	fail()
	want("a short failure", f.owner, title, 0)
	f.exec(`UPDATE paperboat.team_company_failures SET since=now()-interval '11 minutes' WHERE team_id=$1`, f.team)
	fail()
	fail()
	want("a lasting failure", f.owner, title, 1)
	want("not an admin", member, title, 0)
	f.s.works(context.Background(), f.team, logDirectory)
	fail()
	want("a new failure", f.owner, title, 1)

	const left = "Many people left"
	var ids []string
	for _, name := range []string{"p1", "p2", "p3", "p4", "p5"} {
		f.connected(name+f.x, name+"@"+f.domain)
		ids = append(ids, f.user(name+"@"+f.domain))
	}
	f.sync()
	for i, id := range ids {
		if i == 4 {
			f.sync()
			want("four", f.owner, left, 0)
		}
		f.want(200, "PATCH", "/Users/"+id, patch(`{"op":"replace","value":{"active":false}}`))
	}
	if err := f.s.tellOfMany(context.Background()); err != nil {
		t.Fatal(err)
	}
	want("still going on", f.owner, left, 0)
	f.exec(`UPDATE paperboat.team_scim SET left_last=now()-interval '3 minutes' WHERE team_id=$1`, f.team)
	for range 2 {
		if err := f.s.tellOfMany(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	want("five of seven", f.owner, left, 1)
	// Five of a big team are not many; with the next ones in the same hour they are.
	f.exec(`UPDATE paperboat.team_scim SET left_told=false,left_count=5,left_since=now()-interval '20 minutes'+interval '1 second',left_last=now()-interval '3 minutes' WHERE team_id=$1`, f.team)
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT 'many_'||n||$1,'many_'||n||$1,'many_'||n||$1||'@example.test','active' FROM generate_series(1,30) n`, f.x)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) SELECT $1,'many_'||n||$2,1,'member',true FROM generate_series(1,30) n`, f.team, f.x)
	for _, step := range []struct{ count, notices int }{{5, 1}, {25, 2}} {
		f.exec(`UPDATE paperboat.team_scim SET left_count=$2 WHERE team_id=$1`, f.team, step.count)
		if err := f.s.tellOfMany(context.Background()); err != nil {
			t.Fatal(err)
		}
		want(fmt.Sprintf("%d of a big team", step.count), f.owner, left, step.notices)
	}
}

func TestPostgresFailedCompanySignInsAreInTheLog(t *testing.T) {
	c := newCompany(t).live()
	c.person("eve", "eve@elsewhere.test")
	_, err := c.signIn("")
	c.refused("another domain", ErrNotCompanyAddress, err)
	page, err := c.Log(c.ctx, c.owner, c.team, "", 10)
	if err != nil || len(page.Items) != 1 || page.Items[0].Source != logSignIn || page.Items[0].Subject != "eve@elsewhere.test" || page.Items[0].OK || page.Items[0].Answer != ErrNotCompanyAddress.Error() {
		t.Fatalf("%+v %v", page, err)
	}
	c.is(false, "one person's failure is no broken connection", `SELECT EXISTS(SELECT 1 FROM paperboat.team_company_failures WHERE team_id=$1)`, c.team)
	c.signInBroken(c.ctx, c.team, ErrDomainLapsed)
	c.is(true, "nobody gets past this", `SELECT EXISTS(SELECT 1 FROM paperboat.team_company_failures WHERE team_id=$1 AND source='sign_in')`, c.team)
}
