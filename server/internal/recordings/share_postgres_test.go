package recordings

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/recording"
)

// testShareKeys are stand-ins of the real sizes; cli/internal/recording's tests cover what is inside.
func testShareKeys() recording.ShareKeys {
	return recording.ShareKeys{SecretSealed: bytes.Repeat([]byte{1}, recording.KeySealedBytes), KeySealed: bytes.Repeat([]byte{2}, 60), NameSealed: []byte("sealed share name")}
}

// ended indexes a finished recording of machine and returns its id.
func (f *fixture) ended(machine string, keySealed []byte) string {
	f.t.Helper()
	id, now := "rec_"+uuid.NewString(), time.Now().UTC()
	scope := f.team
	if machine != f.prod { // the member's own
		scope = personalScope(f.member)
	}
	f.apply(machine, recording.KindStarted, recording.Report{RecordingID: id, TeamID: scope, SessionID: "sess_share", KeySealed: keySealed, Trigger: recording.TriggerManual, ActorAccountID: f.member, KeyGeneration: 1, StartedAt: now.Add(-time.Minute)})
	f.apply(machine, recording.KindStopped, recording.Report{RecordingID: id, Reason: recording.ReasonSessionEnded, Bytes: 10, Segments: 1, EndedAt: now})
	return id
}

func (f *fixture) apply(machine, event string, r recording.Report) {
	f.t.Helper()
	if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error { return ApplyReportTx(ctx, tx, machine, event, r) }); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) shareRows(id string) int {
	f.t.Helper()
	var n int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.recording_shares WHERE recording_id=$1`, id).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *fixture) audited(event, share string) int {
	f.t.Helper()
	var n int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.audit_events WHERE event_type=$1 AND metadata->>'share_id'=$2`, event, share).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

var opened = recording.ShareOpen{BrowserPublicKeySHA256: "digest"}

const viewByNobody = `"rules": [{"src": ["role:member"], "dst": ["machine:prod"], "allow": ["record"]}]`

// viewByMember lets member replay prod, and no admin: role:member would cover them too.
func (f *fixture) viewByMember() string {
	return `"rules": [{"src": ["user:` + f.member + `@example.test"], "dst": ["machine:prod"], "allow": ["recording_view"]}]`
}

// sharingFixture is a team on a paid plan with a recording key and member as the only one who may replay prod.
func sharingFixture(t *testing.T) *fixture {
	f := newFixture(t)
	f.paid()
	if err := f.policy(`{` + f.viewByMember() + `}`); err != nil {
		t.Fatal(err)
	}
	k1, _ := newKey(t, f.team, 1, nil)
	if _, err := f.s.CreateKey(f.ctx, f.owner, f.team, recording.KeyCreate{Key: k1, Grants: []recording.Grant{f.grant(f.member)}}); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE paperboat.users SET email_verified=true WHERE id=ANY($1)`, []string{f.member, f.bo, f.admin})
	return f
}

// A share for chosen people opens for a verified address on its list and for nobody else; what it returns is the one
// recording's sealed key and nothing of the machine or the account. Only someone who may replay can make, see, change or
// stop it, and each of those is in the audit log.
func TestPostgresRecordingShareForChosenPeople(t *testing.T) {
	f := sharingFixture(t)
	f.exec(`DELETE FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2`, f.team, f.bo) // bo is an outsider
	id := f.ended(f.prod, bytes.Repeat([]byte{7}, recording.KeySealedBytes))
	create := recording.ShareCreate{Audience: recording.ShareEmails, AllowedEmails: []string{f.bo + "@example.test"}, ShareKeys: testShareKeys()}

	if _, err := f.s.CreateShare(f.ctx, f.admin, id, create); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an admin without recording_view shared it: %v", err)
	}
	if _, err := f.s.CreateShare(f.ctx, f.bo, id, create); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an outsider shared it: %v", err)
	}
	for name, change := range map[string]func(*recording.ShareCreate){
		"no list":          func(c *recording.ShareCreate) { c.AllowedEmails = nil },
		"not an address":   func(c *recording.ShareCreate) { c.AllowedEmails = []string{"nobody"} },
		"public with list": func(c *recording.ShareCreate) { c.Audience = recording.SharePublic },
		"other audience":   func(c *recording.ShareCreate) { c.Audience = "everyone" },
		"team with list":   func(c *recording.ShareCreate) { c.Audience = recording.ShareTeam },
		"short key":        func(c *recording.ShareCreate) { c.KeySealed = c.KeySealed[:59] },
		"one minute":       func(c *recording.ShareCreate) { c.TTLSeconds = 60 },
	} {
		bad := create
		change(&bad)
		if _, err := f.s.CreateShare(f.ctx, f.member, id, bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s = %v, want ErrInvalid", name, err)
		}
	}
	share, err := f.s.CreateShare(f.ctx, f.member, id, create)
	if err != nil || !recording.ValidShareID(share.ID) || share.Audience != recording.ShareEmails || share.ExpiresAt != nil || share.CreatedBy != f.member || !slices.Equal(share.AllowedEmails, create.AllowedEmails) {
		t.Fatalf("share = %+v, %v", share, err)
	}
	if _, err := f.s.CreateShare(f.ctx, f.member, id, create); !errors.Is(err, ErrShareExists) {
		t.Fatalf("a second share = %v", err)
	}
	if f.audited("recording.shared", share.ID) != 1 {
		t.Fatal("sharing is not in the audit log")
	}

	out, audience, err := f.s.OpenShare(f.ctx, f.bo, share.ID, opened)
	if err != nil || audience != recording.ShareEmails || out.RecordingID != id || !bytes.Equal(out.KeySealed, create.KeySealed) || string(out.NameSealed) != "sealed share name" || out.EndedAt.Before(out.StartedAt) {
		t.Fatalf("open = %+v %q, %v", out, audience, err)
	}
	if out.MachineID != "" || out.OwnerAccountID != "" || out.Ticket != "" {
		t.Fatalf("the service named the machine or the account: %+v", out)
	}
	if f.audited("recording.share_opened", share.ID) != 1 {
		t.Fatal("opening is not in the audit log")
	}
	if got, team, machine, owner, err := f.s.ResolveShare(f.ctx, f.bo, share.ID); err != nil || got != id || team != f.team || machine != f.prod || owner != f.owner {
		t.Fatalf("ResolveShare = %q %q %q %q %v", got, team, machine, owner, err)
	}
	if _, _, err := f.s.OpenShare(f.ctx, f.member, share.ID, opened); err != nil {
		t.Fatalf("someone who may replay opens the link anyway: %v", err)
	}

	refused := func(what, visitor string, want error) {
		t.Helper()
		if _, _, err := f.s.OpenShare(f.ctx, visitor, share.ID, opened); !errors.Is(err, want) {
			t.Fatalf("%s: open = %v, want %v", what, err, want)
		}
		if _, _, _, _, err := f.s.ResolveShare(f.ctx, visitor, share.ID); !errors.Is(err, want) {
			t.Fatalf("%s: an open page = %v, want %v", what, err, want)
		}
	}
	refused("signed out", "", ErrShareSignIn)
	refused("another address", f.admin, ErrShareNotAllowed)
	f.exec(`UPDATE paperboat.users SET email_verified=false WHERE id=$1`, f.bo)
	refused("an address nobody verified", f.bo, ErrShareNotAllowed)
	f.exec(`UPDATE paperboat.users SET email_verified=true, status='suspended' WHERE id=$1`, f.bo)
	refused("a suspended account", f.bo, ErrShareNotAllowed)
	f.exec(`UPDATE paperboat.users SET status='active' WHERE id=$1`, f.bo)

	// Taking an address off the list stops that person's open page; the link stays the same.
	hour := int64(3600)
	changed, err := f.s.UpdateShare(f.ctx, f.member, id, recording.ShareUpdate{Audience: recording.ShareEmails, AllowedEmails: []string{"else@example.test"}, TTLSeconds: &hour})
	if err != nil || changed.ID != share.ID || changed.ExpiresAt == nil {
		t.Fatalf("update = %+v, %v", changed, err)
	}
	refused("an address taken off", f.bo, ErrShareNotAllowed)
	if _, err := f.s.UpdateShare(f.ctx, f.admin, id, recording.ShareUpdate{TTLSeconds: &hour}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an admin without recording_view changed it: %v", err)
	}
	if f.audited("recording.share_changed", share.ID) != 1 {
		t.Fatal("the change is not in the audit log")
	}

	// The state someone who may replay reads, and the list: which recordings are shared, only for them.
	state, err := f.s.ShareState(f.ctx, f.member, id)
	if err != nil || state.Share == nil || state.Share.ID != share.ID || state.ViewerKey.Generation != 1 || state.PublicRefused != "" || state.EmailsRefused != "" || len(state.KeySealed) != recording.KeySealedBytes {
		t.Fatalf("state = %+v, %v", state, err)
	}
	if _, err := f.s.ShareState(f.ctx, f.admin, id); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an admin without recording_view read the share: %v", err)
	}
	listed := func(account string) recording.Recording {
		t.Helper()
		l, err := f.s.List(f.ctx, account, f.team, Filter{})
		if err != nil || len(l.Recordings) != 1 {
			t.Fatalf("list = %+v, %v", l, err)
		}
		return l.Recordings[0]
	}
	if r := listed(f.member); !r.Shareable || r.Share == nil || r.Share.Audience != recording.ShareEmails || r.Share.ExpiresAt == nil {
		t.Fatalf("listed = %+v", r)
	}
	if r := listed(f.admin); r.Shareable || r.Share != nil {
		t.Fatalf("an admin who may not replay sees the share: %+v", r)
	}

	// Renaming renames the shared page too.
	if err := f.s.Rename(f.ctx, f.member, id, recording.Name{NameSealed: []byte("sealed name"), ShareNameSealed: []byte("sealed new share name")}); err != nil {
		t.Fatal(err)
	}
	if out, _, err := f.s.OpenShare(f.ctx, f.member, share.ID, opened); err != nil || string(out.NameSealed) != "sealed new share name" {
		t.Fatalf("after a rename = %q, %v", out.NameSealed, err)
	}

	if err := f.s.StopShare(f.ctx, f.admin, id); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an admin without recording_view stopped it: %v", err)
	}
	if err := f.s.StopShare(f.ctx, f.member, id); err != nil {
		t.Fatal(err)
	}
	refused("a stopped share", f.member, ErrShareEnded)
	if err := f.s.StopShare(f.ctx, f.member, id); err != nil || f.audited("recording.share_stopped", share.ID) != 1 {
		t.Fatalf("stopping twice = %v", err)
	}
	if r := listed(f.member); !r.Shareable || r.Share != nil {
		t.Fatalf("listed after stopping = %+v", r)
	}
}

// Anyone with the link opens a public share, and the log does not say which account did. What ends it: the end it was
// given, a stricter policy, its creator losing the recording or their account, and the recording or its machine going.
func TestPostgresRecordingShareEnds(t *testing.T) {
	f := sharingFixture(t)
	key := bytes.Repeat([]byte{7}, recording.KeySealedBytes)
	public := recording.ShareCreate{Audience: recording.SharePublic, ShareKeys: testShareKeys()}
	share := func(id string, in recording.ShareCreate) string {
		t.Helper()
		out, err := f.s.CreateShare(f.ctx, f.member, id, in)
		if err != nil {
			t.Fatal(err)
		}
		return out.ID
	}
	live := func(what, share string, want bool) {
		t.Helper()
		_, _, openErr := f.s.OpenShare(f.ctx, "", share, opened)
		_, _, _, _, readErr := f.s.ResolveShare(f.ctx, "", share)
		for _, err := range []error{openErr, readErr} {
			if want && err != nil || !want && !errors.Is(err, ErrShareEnded) {
				t.Fatalf("%s: open = %v, read = %v, want live %v", what, openErr, readErr, want)
			}
		}
	}

	id := f.ended(f.prod, key)
	link := share(id, public)
	live("signed out", link, true)
	if _, _, err := f.s.OpenShare(f.ctx, f.bo, link, opened); err != nil {
		t.Fatal(err)
	}
	var named int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.audit_events WHERE event_type='recording.share_opened' AND metadata->>'share_id'=$1 AND actor_user_id IS NOT NULL`, link).Scan(&named); err != nil || named != 0 || f.audited("recording.share_opened", link) == 0 {
		t.Fatalf("a public link's opens: %d name an account, %v", named, err)
	}
	other := share(f.ended(f.prod, key), public)
	if got, _, _, _, err := f.s.ResolveShare(f.ctx, "", other); err != nil || got == id {
		t.Fatalf("another share resolves to this recording: %q, %v", got, err)
	}
	live("no such share", "rsh_"+"AAAAAAAAAAAAAAAAAAAAAA", false)

	// Policy: people only, then nobody, then as before; a share waits for the policy, so allowing it again is enough.
	if err := f.policy(`{"recording_sharing": "emails", ` + f.viewByMember() + `}`); err != nil {
		t.Fatal(err)
	}
	live("people only", link, false)
	var refused *ShareRefusedError
	third := f.ended(f.prod, key)
	if _, err := f.s.CreateShare(f.ctx, f.member, third, public); !errors.As(err, &refused) || refused.Reason != recording.ShareRefusedPolicy {
		t.Fatalf("a public share against the policy = %v", err)
	}
	if state, err := f.s.ShareState(f.ctx, f.member, id); err != nil || state.PublicRefused != recording.ShareRefusedPolicy || state.EmailsRefused != "" || state.Share != nil {
		t.Fatalf("state = %+v, %v", state, err)
	}
	chosen := recording.ShareCreate{Audience: recording.ShareEmails, AllowedEmails: []string{f.bo + "@example.test"}, ShareKeys: testShareKeys()}
	people := share(third, chosen)
	if _, err := f.s.UpdateShare(f.ctx, f.member, third, recording.ShareUpdate{Audience: recording.SharePublic}); !errors.As(err, &refused) {
		t.Fatalf("widening it against the policy = %v", err)
	}
	if err := f.policy(`{"recording_sharing": "off", ` + f.viewByMember() + `}`); err != nil {
		t.Fatal(err)
	}
	live("sharing off", people, false)
	if _, err := f.s.CreateShare(f.ctx, f.member, id, chosen); !errors.As(err, &refused) {
		t.Fatalf("sharing while it is off = %v", err)
	}
	if err := f.policy(`{` + f.viewByMember() + `}`); err != nil {
		t.Fatal(err)
	}
	live("sharing on again", link, true)

	// Whoever made it: their recording_view rule, their team, their account.
	if err := f.policy(`{` + viewByNobody + `}`); err != nil {
		t.Fatal(err)
	}
	live("the creator may not replay any more", link, false)
	if err := f.policy(`{` + f.viewByMember() + `}`); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE paperboat.users SET status='suspended' WHERE id=$1`, f.member)
	live("the creator's account is suspended", link, false)
	f.exec(`UPDATE paperboat.users SET status='active' WHERE id=$1`, f.member)
	live("the creator is back", link, true)

	now := time.Now()
	f.s.now = func() time.Time { return now }
	if _, err := f.s.UpdateShare(f.ctx, f.member, id, recording.ShareUpdate{TTLSeconds: new(int64(recording.MinShareTTL / time.Second))}); err != nil {
		t.Fatal(err)
	}
	live("before its end", link, true)
	now = now.Add(recording.MinShareTTL + time.Second)
	live("past its end", link, false)
	again := share(id, public) // an ended share makes room for a new one, with a new link
	if again == link || f.shareRows(id) != 1 {
		t.Fatal("a new share kept the ended one")
	}

	// A running recording, one whose machine did not report its key, and one that is gone.
	running := "rec_" + uuid.NewString()
	f.apply(f.prod, recording.KindStarted, recording.Report{RecordingID: running, TeamID: f.team, SessionID: "sess_share", KeySealed: key, Trigger: recording.TriggerManual, ActorAccountID: f.member, KeyGeneration: 1, StartedAt: time.Now().UTC()})
	if _, err := f.s.CreateShare(f.ctx, f.member, running, public); !errors.Is(err, ErrShareRunning) {
		t.Fatalf("sharing a running recording = %v", err)
	}
	if _, err := f.s.CreateShare(f.ctx, f.member, f.ended(f.prod, nil), public); !errors.Is(err, ErrShareNoKey) {
		t.Fatalf("sharing one without a key = %v", err)
	}
	f.apply(f.prod, recording.KindDeleted, recording.Report{RecordingID: id, Reason: recording.ReasonRetention})
	live("a deleted recording", again, false)
	if f.shareRows(id) != 0 {
		t.Fatal("a deleted recording's share is still stored")
	}
	f.exec(`UPDATE paperboat.user_machines SET deleted_at=now() WHERE id=$1`, f.prod)
	live("a removed machine", other, false)
	if f.shareRows(third) != 0 {
		t.Fatal("a removed machine's share is still stored")
	}
}

// On the Free plan the owner shares a recording with chosen people; anyone with the link needs a paid plan, and a plan
// that ends ends such a share.
func TestPostgresPersonalRecordingShareFollowsThePlan(t *testing.T) {
	f := newFixture(t)
	mine, scope := "mmine_"+f.team, personalScope(f.member)
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online) VALUES($1,$2,$1,'mine','linux','amd64','/w','online','occupied',true)`, mine, f.member)
	t.Cleanup(func() {
		c := context.Background()
		_, _ = f.store.SQL().ExecContext(c, `DELETE FROM paperboat.session_recordings WHERE machine_id=$1`, mine)
		_, _ = f.store.SQL().ExecContext(c, `DELETE FROM paperboat.recording_key_grants WHERE team_id=$1`, scope)
		_, _ = f.store.SQL().ExecContext(c, `DELETE FROM paperboat.recording_keys WHERE team_id=$1`, scope)
		_, _ = f.store.SQL().ExecContext(c, `DELETE FROM paperboat.billing_workspaces WHERE user_id=$1`, f.member)
		_, _ = f.store.SQL().ExecContext(c, `DELETE FROM paperboat.user_machines WHERE id=$1`, mine)
	})
	k1, _ := newKey(t, scope, 1, nil)
	if _, err := f.s.CreateKey(f.ctx, f.member, personalWorkspace, recording.KeyCreate{Key: k1, Grants: []recording.Grant{f.grant(f.member)}}); err != nil {
		t.Fatal(err)
	}
	id := f.ended(mine, bytes.Repeat([]byte{7}, recording.KeySealedBytes))
	public := recording.ShareCreate{Audience: recording.SharePublic, ShareKeys: testShareKeys()}
	var refused *ShareRefusedError
	if _, err := f.s.CreateShare(f.ctx, f.member, id, public); !errors.As(err, &refused) || refused.Reason != recording.ShareRefusedPlan {
		t.Fatalf("a public share on Free = %v", err)
	}
	if state, err := f.s.ShareState(f.ctx, f.member, id); err != nil || state.PublicRefused != recording.ShareRefusedPlan || state.EmailsRefused != "" {
		t.Fatalf("state = %+v, %v", state, err)
	}
	if _, err := f.s.CreateShare(f.ctx, f.bo, id, public); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another account shared it: %v", err)
	}
	if _, err := f.s.CreateShare(f.ctx, f.member, id, recording.ShareCreate{Audience: recording.ShareTeam, ShareKeys: testShareKeys()}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a share for the team of a personal recording = %v", err)
	}
	f.exec(`UPDATE paperboat.users SET email_verified=true WHERE id=$1`, f.bo)
	share, err := f.s.CreateShare(f.ctx, f.member, id, recording.ShareCreate{Audience: recording.ShareEmails, AllowedEmails: []string{f.bo + "@example.test"}, ShareKeys: testShareKeys()})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.OpenShare(f.ctx, f.bo, share.ID, opened); err != nil {
		t.Fatalf("a chosen person on Free = %v", err)
	}
	if f.audited("recording.share_opened", share.ID) != 1 {
		t.Fatal("opening is not in the owner's log")
	}
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,user_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','pro-monthly',1,now()-interval '1 hour',now()+interval '1 hour')`, "bw-"+f.member, f.member)
	if _, err := f.s.UpdateShare(f.ctx, f.member, id, recording.ShareUpdate{Audience: recording.SharePublic}); err != nil {
		t.Fatalf("a public share on Pro = %v", err)
	}
	if _, _, err := f.s.OpenShare(f.ctx, "", share.ID, opened); err != nil {
		t.Fatal(err)
	}
	f.exec(`DELETE FROM paperboat.billing_workspaces WHERE user_id=$1`, f.member)
	if _, _, err := f.s.OpenShare(f.ctx, "", share.ID, opened); !errors.Is(err, ErrShareEnded) {
		t.Fatalf("a public share after the plan ended = %v", err)
	}
}

// A share for the team opens for every member, also one who may not replay the machine's recordings, and for nobody
// else: a member who leaves, or whose team asks for a sign-in that is due, is out at once. The policy's "off" ends it.
func TestPostgresRecordingShareForTheTeam(t *testing.T) {
	f := sharingFixture(t)
	f.exec(`DELETE FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2`, f.team, f.bo) // bo is an outsider
	id := f.ended(f.prod, bytes.Repeat([]byte{7}, recording.KeySealedBytes))
	share, err := f.s.CreateShare(f.ctx, f.member, id, recording.ShareCreate{Audience: recording.ShareTeam, ShareKeys: testShareKeys()})
	if err != nil || share.Audience != recording.ShareTeam || len(share.AllowedEmails) != 0 {
		t.Fatalf("share = %+v, %v", share, err)
	}
	opens := func(what, visitor string, want error) {
		t.Helper()
		if _, _, err := f.s.OpenShare(f.ctx, visitor, share.ID, opened); !errors.Is(err, want) {
			t.Fatalf("%s: open = %v, want %v", what, err, want)
		}
		if _, _, _, _, err := f.s.ResolveShare(f.ctx, visitor, share.ID); !errors.Is(err, want) {
			t.Fatalf("%s: an open page = %v, want %v", what, err, want)
		}
	}
	opens("a member who may not replay", f.admin, nil)
	opens("signed out", "", ErrShareSignIn)
	opens("an outsider", f.bo, ErrShareNotAllowed)

	f.exec(`UPDATE paperboat.teams SET sso_required=true, sso_session_seconds=86400 WHERE team_id=$1`, f.team)
	opens("a member whose sign-in is due", f.admin, teams.ErrSSORequired)
	opens("the owner, who comes in without it", f.owner, nil)
	var bypassed int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.audit_events WHERE event_type='sso.bypassed' AND resource_id=$1`, f.team).Scan(&bypassed); err != nil || bypassed != 1 {
		t.Fatalf("the owner's way in without the sign-in is recorded %d times, %v", bypassed, err)
	}
	f.exec(`UPDATE paperboat.teams SET sso_required=false WHERE team_id=$1`, f.team)

	f.exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, f.team, f.admin)
	opens("a member who left", f.admin, ErrShareNotAllowed)
	f.exec(`UPDATE paperboat.team_members SET active=true WHERE team_id=$1 AND account_id=$2`, f.team, f.admin)

	for mode, want := range map[string]error{"emails": nil, "off": ErrShareEnded} {
		if err := f.policy(`{"recording_sharing": "` + mode + `", ` + f.viewByMember() + `}`); err != nil {
			t.Fatal(err)
		}
		opens("recording_sharing "+mode, f.admin, want)
	}
}
