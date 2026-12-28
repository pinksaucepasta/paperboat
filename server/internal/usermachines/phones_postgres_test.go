package usermachines

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// Phones and computers are one list: online first, then offline, each by name, one total, one search, the same filters
// and one cursor. A phone is listed to its own account only, and in no team's list.
func TestPhonesAreInTheMachineListPostgres(t *testing.T) {
	f, source, _ := newWorkspaceDescriptorFixture(t)
	personal := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	team := workspace.WithContext(f.ctx, workspace.Scope{ID: f.teamOne, TeamID: f.teamOne})
	mate := addTeammate(t, f)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	id := func(name string) string { return phoneID("app_pg_" + name + "_" + f.suffix) }
	for name, account := range map[string]string{"open": f.account, "closed": f.account, "never": f.account, "mate": mate} {
		addCLISession(t, f, "app_pg_"+name+"_"+f.suffix, account, "app")
	}
	addCLISession(t, f, "app_pg_desktop_"+f.suffix, f.account, "desktop")
	exec(`UPDATE paperboat.user_machines SET alias='kilo',online=true,state='online' WHERE id=$1`, f.machine)
	exec(`UPDATE paperboat.user_machines SET alias='mike',online=false,state='offline' WHERE id=$1`, source)
	for name, set := range map[string]string{"open": "'My Pixel 9'|now()", "closed": "'Living Room TV'|now()-interval '1 hour'", "never": "'Old Phone'|NULL"} {
		label, seen, _ := strings.Cut(set, "|")
		exec(`UPDATE paperboat.phones SET name=`+label+` WHERE id=$1`, id(name))
		exec(`UPDATE paperboat.cli_client_sessions SET last_used_at=`+seen+` WHERE id=$1`, "app_pg_"+name+"_"+f.suffix)
		if name == "open" { // it holds the account wait; the others were last used and then closed
			exec(`UPDATE paperboat.phones SET seen_at=now() WHERE id=$1`, id(name))
		}
	}
	walk := func(opts InventoryOptions) (ids []string, total int) {
		t.Helper()
		for range 10 {
			page, count, more, err := f.service.ListInventory(personal, f.account, opts)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range page {
				ids = append(ids, m.ID)
				if (m.Phone != nil) != strings.Contains(m.ID, "app_pg_") || m.Online != (m.State == "online") {
					t.Fatalf("listed %+v", m)
				}
			}
			if total = count; !more {
				return ids, total
			}
			last := page[len(page)-1].Position()
			opts.After = &last
		}
		t.Fatal("paging never ended")
		return nil, 0
	}
	all := []string{f.machine, id("open"), id("closed"), source, id("never")}
	for _, limit := range []int{1, 2, 50} {
		if ids, total := walk(InventoryOptions{Limit: limit}); !slices.Equal(ids, all) || total != len(all) {
			t.Fatalf("pages of %d = %v total %d, want %v", limit, ids, total, all)
		}
	}
	for name, test := range map[string]struct {
		opts InventoryOptions
		want []string
	}{
		"search by name":  {InventoryOptions{Q: "PIXEL"}, []string{id("open")}},
		"search by id":    {InventoryOptions{Q: id("closed")}, []string{id("closed")}},
		"online":          {InventoryOptions{State: "online"}, all[:2]},
		"offline":         {InventoryOptions{State: "offline"}, all[2:]},
		"platform":        {InventoryOptions{Platform: "android"}, []string{id("open"), id("closed"), id("never")}},
		"app kind":        {InventoryOptions{Platform: "app"}, []string{id("open"), id("closed"), id("never")}},
		"other platform":  {InventoryOptions{Platform: "linux"}, []string{f.machine, source}},
		"mine":            {InventoryOptions{Owner: "mine"}, all},
		"shared with me":  {InventoryOptions{Owner: "shared"}, nil},
		"by a tag":        {InventoryOptions{Tag: "prod"}, nil},
		"recipe machines": {InventoryOptions{Source: "recipe"}, nil},
	} {
		test.opts.Limit = 50
		if ids, total := walk(test.opts); !slices.Equal(ids, test.want) || total != len(test.want) {
			t.Errorf("%s = %v total %d, want %v", name, ids, total, test.want)
		}
	}
	if past, total, _, err := f.service.ListInventory(personal, f.account, InventoryOptions{Limit: 2, Offset: 50}); err != nil || len(past) != 0 || total != len(all) {
		t.Errorf("past the end = %v total %d, %v", past, total, err)
	}
	summary, err := f.service.Summary(personal, f.account)
	if err != nil || summary.Total != 5 || summary.ByState["online"] != 2 || summary.ByPlatform["android"] != 3 || summary.ByPlatform["app"] != 3 {
		t.Errorf("summary = %+v, %v", summary, err)
	}
	for _, account := range []string{f.account, mate} {
		listed, _, _, err := f.service.ListInventory(team, account, InventoryOptions{Limit: 50})
		if err != nil || slices.ContainsFunc(listed, func(m UserMachine) bool { return m.Phone != nil }) {
			t.Errorf("the team's list for %s = %+v, %v; want no phone", account, listed, err)
		}
	}
	// Signing out takes the phone off the list at once.
	exec(`UPDATE paperboat.cli_client_sessions SET state='revoked',revoked_at=now() WHERE id=$1`, "app_pg_open_"+f.suffix)
	if ids, _ := walk(InventoryOptions{Limit: 50, Platform: "android"}); slices.Contains(ids, id("open")) {
		t.Errorf("a signed-out phone is listed: %v", ids)
	}
}

// A phone is read and renamed only by its own account and only while it is signed in; the name keeps its spaces and
// capitals and is refused when blank, too long or holding a line break. Nothing that needs a computer finds a phone.
func TestPhoneReadRenameAndNoMorePostgres(t *testing.T) {
	f, _, _ := newWorkspaceDescriptorFixture(t)
	ctx := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	mate := addTeammate(t, f)
	session, mateSession, desktop := "app_rn_"+f.suffix, "app_rn_mate_"+f.suffix, "desktop_rn_"+f.suffix
	addCLISession(t, f, session, f.account, "app")
	addCLISession(t, f, mateSession, mate, "app")
	addCLISession(t, f, desktop, f.account, "desktop")
	phone, other := phoneID(session), phoneID(mateSession)
	got, err := f.service.Phone(ctx, f.account, phone)
	if err != nil || got.ID != phone || got.Alias != "Pixel" || got.Platform != "android" {
		t.Fatalf("get = %+v, %v", got, err)
	}
	renamed, err := f.service.UpdatePhone(ctx, f.account, phone, new("  Anvit's Pixel 6a "), nil, 120)
	if err != nil || renamed.Alias != "Anvit's Pixel 6a" {
		t.Fatalf("rename = %+v, %v; want the trimmed name kept as typed", renamed, err)
	}
	for _, name := range []string{"", "   ", "two\nlines", strings.Repeat("x", 121)} {
		if _, err := f.service.UpdatePhone(ctx, f.account, phone, &name, nil, 120); !errors.Is(err, ErrInvalidPhoneName) {
			t.Fatalf("rename to %q = %v, want ErrInvalidPhoneName", name, err)
		}
	}
	if _, err := f.service.UpdatePhone(ctx, f.account, other, new("mine now"), nil, 120); !errors.Is(err, ErrNotFound) {
		t.Fatalf("renaming another account's phone = %v, want ErrNotFound", err)
	}
	if _, err := f.service.Phone(ctx, f.account, other); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reading another account's phone = %v, want ErrNotFound", err)
	}
	intent := TransferIntent{Mode: "automatic", DeclaredBytes: 1}
	for name, use := range map[string]func() error{
		"read as a computer": func() error { _, err := f.service.Get(ctx, f.account, phone); return err },
		"terminal": func() error {
			_, err := f.service.ConnectTerminalSession(ctx, f.account, f.machine, phone, desktop, "")
			return err
		},
		"exec": func() error {
			_, err := f.service.ExecDescriptor(ctx, f.account, f.machine, phone, desktop, "op_1")
			return err
		},
		"ssh": func() error {
			_, err := f.service.SSHDescriptor(ctx, f.account, f.machine, phone, desktop, "op_2")
			return err
		},
		"files as to a computer": func() error {
			_, err := f.service.FileTransferDescriptor(ctx, f.account, f.machine, phone, desktop, "", intent)
			return err
		},
		"holding files": func() error {
			_, err := f.service.SendToApp(ctx, f.account, phone, phone, desktop, "fb_rn", 1, intent)
			return err
		},
		"Inbox": func() error { return f.service.CanManageInbox(ctx, f.account, phone) },
	} {
		if err := use(); err == nil {
			t.Errorf("%s: a phone's id was accepted", name)
		}
	}
}
