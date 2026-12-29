package flowlog

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/resourceusage"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
)

// What a row says was reached, of which kind and from where, and the refusals the server decides.
func TestFlowNamesKindsAndRefusalsOnPostgres(t *testing.T) {
	f := openFixture(t)
	now := time.Now().UTC()
	ctx := context.Background()
	s := f.service(nil)
	t.Cleanup(func() { f.exec(`DELETE FROM paperboat.machine_port_names WHERE machine_id=$1`, f.machine) })
	f.exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,port) VALUES('pn_web'||$1,'machine',$4,'web',$2,$3,'port',3000)`, f.s, f.machine, f.owner, f.team)
	f.exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,target,address) VALUES('pn_nas'||$1,'machine',$4,'nas',$2,$3,'host','192.168.1.10','127.100.129.77')`, f.s, f.machine, f.owner, f.team)
	f.exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,target,address) VALUES('pn_net'||$1,'machine',$4,'lan',$2,$3,'subnet','10.1.0.0/24',NULL)`, f.s, f.machine, f.owner, f.team)

	authority := func(name, kind, resource, capability string) string {
		id := "fl_" + name + "_" + f.s
		f.exec(`INSERT INTO paperboat.native_usage_authorities(access_session_id,machine_id,installation_generation,workspace_id,resource_kind,resource_id,resource_name,machine_name,capabilities,admitted_at,expires_at,retain_until,actor_account_id)
VALUES($1,$2,1,'team:'||$3,$4,$1,$5,'host',ARRAY[$6]::text[],now()-interval '1 hour',now()+interval '1 hour',now()+interval '1 day',$7)`, id, f.machine, f.team, kind, resource, capability, f.member)
		return id
	}
	service := authority("port", "machine_service", "host:3000", "private_access")
	exit := authority("exit", "machine_service", "host:443", "private_access")
	terminal := authority("term", "terminal", "deploy", "terminal")
	channel := "fl_chan_" + f.s
	if err := (&resourceusage.Service{Store: f.store}).RecordBrowserFlow(ctx, channel, f.machine, "node", f.member, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	lan := "fl_lan_" + f.s
	f.exec(`INSERT INTO paperboat.user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,expires_at,created_at,team_id,capabilities,machine_service_port,machine_service_source_kind,machine_service_source_id,machine_service_source_generation,machine_service_team_fence)
VALUES('control_plane_signed',$1,$2,$3,$2,$4,'',now()+interval '1 hour',now()-interval '1 hour',$5,ARRAY['private_access'],22,'lan_service','pn_nas'||$6,1,paperboat.machine_service_team_fence($3,$2,'lan_service','pn_nas'||$6,$5))`, lan, f.machine, f.member, f.client, f.team, f.s)
	// The member's phone.
	app := "fl_app_" + f.s
	f.exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,$1,'Phone','app','android',ARRAY['machines:connect'],'active',now(),now())`, app, f.member)
	f.exec(`INSERT INTO paperboat.peer_endpoint_certificates(fingerprint,user_id,endpoint_id,role,generation,serial,certificate,quic_public_key,issued_at,expires_at,key_id,signer_public_key)
VALUES(sha256(convert_to('q'||$2,'UTF8')),$1,$2,'cli',1,1,decode(repeat('00',200),'hex'),sha256(convert_to('k'||$2,'UTF8')),now()-interval '1 minute',now()+interval '1 day','key',sha256(convert_to('k'||$2,'UTF8')))`, f.member, app)
	f.exec(`INSERT INTO paperboat.peer_network_identities(user_id,endpoint_id,role,endpoint_generation,machine_generation,key_generation,wireguard_public_key,quic_certificate_fingerprint,virtual_address,created_at,updated_at)
VALUES($1,$2,'cli',1,0,1,sha256(convert_to('wg'||$2,'UTF8')),sha256(convert_to('q'||$2,'UTF8')),('100.75.'||(abs(hashtext($2))%200)||'.'||(1+abs(hashtext($2||'x'))%200))::inet,now(),now())`, f.member, app)

	type said struct {
		consumer, target, source string
		session, final           bool
	}
	read := func(id string) said {
		t.Helper()
		var r said
		var session, final sql.NullString
		if err := f.store.SQL().QueryRowContext(ctx, `SELECT consumer,coalesce(target,''),coalesce(src_machine_name,''),access_session_id,final_sequence::text FROM paperboat.flow_events WHERE flow_key=$1`, "h:"+f.machine+":"+id).
			Scan(&r.consumer, &r.target, &r.source, &session, &final); err != nil {
			t.Fatal(err)
		}
		r.session, r.final = session.Valid, final.Valid
		return r
	}
	computer := "fl-src-" + f.s
	for _, c := range []struct {
		name, session, consumer, target, mode, endpoint string
		want                                            said
	}{
		{"named port", service, "private_tcp", "3000", "direct", f.srcMachine, said{"private_tcp", "web:3000", computer, true, false}},
		{"port without a name", service, "private_tcp", "4000", "direct", f.srcMachine, said{"private_tcp", "4000", computer, true, false}},
		{"published device", lan, "private_tcp", "192.168.1.10:22", "direct", f.srcMachine, said{"private_tcp", "nas:22", computer, true, false}},
		{"address in a network", service, "private_tcp", "10.1.0.7:22", "direct", f.srcMachine, said{"private_tcp", "10.1.0.7:22", computer, true, false}},
		{"exit node", exit, nativeflow.ExitNode, "93.184.216.34:443", "direct", f.srcMachine, said{nativeflow.ExitNode, "", computer, false, false}},
		{"terminal", terminal, "terminal", "", "direct", f.srcMachine, said{"terminal", "deploy", computer, true, false}},
		{"phone", service, "private_tcp", "3000", "direct", app, said{"private_tcp", "web:3000", "App", true, false}},
		{"console files", channel, nativeflow.Files, "", "edge", "", said{nativeflow.Files, "", "Console", true, false}},
	} {
		fl := openFlow(now)
		fl.AccessSessionID, fl.Consumer, fl.Target, fl.Mode, fl.PeerEndpointID = c.session, c.consumer, c.target, c.mode, c.endpoint
		if receipt := ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{fl}}); len(receipt.Rejected) != 0 {
			t.Errorf("%s: rejected", c.name)
			continue
		}
		if got := read(fl.ID); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}

	// Nobody signed in: the row is the guest's, never the account the attachment is charged to.
	guest := "fl_guest_" + f.s
	if err := (&resourceusage.Service{Store: f.store}).RecordBrowserChannel(ctx, guest, f.machine, "node", "", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, consumer := range []string{"recording", nativeflow.Files} {
		watched := openFlow(now)
		watched.AccessSessionID, watched.Consumer, watched.Mode = guest, consumer, "edge"
		ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{watched}})
		var account, email string
		if err := f.store.SQL().QueryRowContext(ctx, `SELECT coalesce(src_account_id,''),coalesce(src_email,'') FROM paperboat.flow_events WHERE flow_key=$1`, "h:"+f.machine+":"+watched.ID).Scan(&account, &email); err != nil || account != "" || email != "Guest" {
			t.Errorf("a guest's %s row names %q %q, want Guest alone (%v)", consumer, account, email, err)
		}
	}
	// A signed-in viewer of a shared recording keeps their own account and email.
	signedIn := "fl_signed_" + f.s
	if err := (&resourceusage.Service{Store: f.store}).RecordBrowserChannel(ctx, signedIn, f.machine, "node", f.member, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	viewer := openFlow(now)
	viewer.AccessSessionID, viewer.Consumer, viewer.Mode = signedIn, "recording", "edge"
	ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{viewer}})
	var viewerAccount, viewerEmail string
	if err := f.store.SQL().QueryRowContext(ctx, `SELECT coalesce(src_account_id,''),coalesce(src_email,'') FROM paperboat.flow_events WHERE flow_key=$1`, "h:"+f.machine+":"+viewer.ID).Scan(&viewerAccount, &viewerEmail); err != nil || viewerAccount != f.member || viewerEmail != f.member+"@example.test" {
		t.Errorf("a signed-in viewer's row names %q %q, want %q %q (%v)", viewerAccount, viewerEmail, f.member, f.member+"@example.test", err)
	}

	// A row that still takes connections in stays open until the host says it does not.
	row := openFlow(now)
	row.AccessSessionID, row.Count, row.Growing, row.EndedAt, row.CloseReason = terminal, 3, true, &row.LastSeen, "closed"
	ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{row}})
	if read(row.ID).final {
		t.Error("a growing row is final")
	}
	row.Growing = false
	ingest(t, s, f.machine, nativeflow.Batch{Flows: []nativeflow.Flow{row}})
	if !read(row.ID).final {
		t.Error("a row that stopped growing is not final")
	}

	// Refusals: one row per thing asked, counting the tries; each target keeps its own.
	// An address not of the published host or subnet leaves no target.
	for _, in := range []Refusal{
		{Consumer: "private_tcp", Reason: "port_not_allowed", Target: "3000"},
		{Consumer: "private_tcp", Reason: "port_not_allowed", Target: "3000"},
		{Consumer: "private_tcp", Reason: "port_not_allowed", Target: "4000"},
		{Consumer: "private_tcp", Reason: "private_access_off", Service: "pn_nas" + f.s, Target: "192.168.1.10:22", CLISession: app},
		{Consumer: "private_tcp", Reason: "port_not_allowed", Service: "pn_nas" + f.s, Target: "192.168.1.11:22"},
		{Consumer: "private_tcp", Reason: "port_not_allowed", Service: "pn_net" + f.s, Target: "10.2.0.7:22"},
		{Consumer: "private_tcp", Reason: "port_not_allowed", Service: "pn_net" + f.s, Target: "10.1.0.7:22"},
		{Consumer: nativeflow.ExitNode, Reason: "policy", Target: "example.test:443"},
		{Capability: "terminal", Reason: "outside_recipe_reach", Console: true},
		{Capability: "terminal", Reason: "machine_deleted"}, // not a refusal of access
	} {
		in.Machine, in.Actor = f.machine, f.member
		if err := s.RecordDenied(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := f.store.SQL().QueryContext(ctx, `SELECT concat_ws(' ',consumer,reason,coalesce(target,'-'),coalesce(src_machine_name,'-'),count) FROM paperboat.flow_events WHERE dst_machine_id=$1 AND path_mode='server' ORDER BY id`, f.machine)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		got = append(got, line)
	}
	want := []string{"private_tcp port_not_allowed web:3000 - 2", "private_tcp port_not_allowed 4000 - 1",
		"private_tcp private_access_off nas:22 App 1", "private_tcp port_not_allowed - - 2", "private_tcp port_not_allowed 10.1.0.7:22 - 1",
		"exit_node policy - - 1", "terminal outside_recipe_reach - Console 1"}
	if !slices.Equal(got, want) {
		t.Errorf("refusals = %q, want %q", got, want)
	}

	// With the machine in several of the actor's teams and none named, the refusal goes to the machine's own workspace.
	team2 := "fl-team2-" + f.s
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM paperboat.team_resource_bindings WHERE team_id=$1`,
			`DELETE FROM paperboat.team_members WHERE team_id=$1`,
			`DELETE FROM paperboat.teams WHERE team_id=$1`,
		} {
			if _, err := f.store.SQL().ExecContext(context.Background(), q, team2); err != nil {
				t.Error(err)
			}
		}
	})
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team2, f.owner)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, team2, f.member)
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, team2, f.machine, f.owner)
	if err := s.RecordDenied(ctx, Refusal{Machine: f.machine, Actor: f.member, Consumer: "private_tcp", Reason: "policy", Target: "9999"}); err != nil {
		t.Fatal(err)
	}
	var ambiguousWS string
	if err := f.store.SQL().QueryRowContext(ctx, `SELECT workspace_id FROM paperboat.flow_events WHERE dst_machine_id=$1 AND path_mode='server' AND target='9999'`, f.machine).Scan(&ambiguousWS); err != nil || ambiguousWS != "personal:"+f.owner {
		t.Errorf("unnamed multi-team refusal workspace = %q, want personal:%s (%v)", ambiguousWS, f.owner, err)
	}
}
