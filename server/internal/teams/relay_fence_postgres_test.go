package teams

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Every way out of a team fences the relay grants of the person's logins and personal machines, without an open access
// session. The machine they enrolled for the team and everybody else keep theirs, and the removal gets through while the
// person's machines refresh their configuration and their access sessions end.
func TestPostgresLeavingATeamFencesTheRelayGrants(t *testing.T) {
	for way, leave := range map[string]func(*policyFixture, uint64) error{
		"remove": func(f *policyFixture, generation uint64) error {
			_, err := f.service.Mutate(f.ctx, f.owner, f.team, MutationRequest{OperationID: "remove", ExpectedGeneration: generation, Action: "remove", AccountID: f.admin})
			return err
		},
		"leave": func(f *policyFixture, generation uint64) error {
			_, err := f.service.Mutate(f.ctx, f.admin, f.team, MutationRequest{OperationID: "leave", ExpectedGeneration: generation, Action: "leave"})
			return err
		},
		"directory": func(f *policyFixture, _ uint64) error {
			return f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
				if err := LockFor(ctx, tx, f.team); err != nil {
					return err
				}
				return DeprovisionMemberTx(ctx, tx, f.team, f.admin, "")
			})
		},
	} {
		t.Run(way, func(t *testing.T) {
			f := newPolicyFixture(t)
			own := "mown_" + f.admin
			t.Cleanup(func() {
				for _, q := range []string{`DELETE FROM paperboat.user_machine_access_sessions WHERE user_id=ANY($1)`, `DELETE FROM paperboat.peer_network_identities WHERE user_id=ANY($1)`,
					`DELETE FROM paperboat.peer_endpoint_certificates WHERE user_id=ANY($1)`, `DELETE FROM paperboat.cli_client_sessions WHERE user_id=ANY($1)`,
					`DELETE FROM paperboat.user_machines WHERE user_id=ANY($1)`} {
					_, _ = f.store.SQL().ExecContext(context.Background(), q, []string{f.admin, f.member})
				}
			})
			f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online) VALUES($1,$2,$1,'own','linux','amd64','/w','online','occupied',true)`, own, f.admin)
			f.exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at)
SELECT 'cli_'||u,u,'client','l','desktop','test',ARRAY['machines:connect'],'active',now(),now() FROM unnest($1::text[]) u`, []string{f.admin, f.member})
			for i, e := range [][3]string{{f.admin, "cli_" + f.admin, "cli"}, {f.member, "cli_" + f.member, "cli"}, {f.admin, own, "machine"}, {f.admin, f.runner, "machine"}} {
				f.exec(`INSERT INTO paperboat.peer_endpoint_certificates(fingerprint,user_id,endpoint_id,role,generation,serial,certificate,quic_public_key,issued_at,expires_at,key_id,signer_public_key)
VALUES(sha256(convert_to('q'||$2,'UTF8')),$1,$2,$3,1,1,decode(repeat('00',200),'hex'),sha256(convert_to('k'||$2,'UTF8')),now()-interval '1 minute',now()+interval '1 day','key',sha256(convert_to('k'||$2,'UTF8')))`, e[0], e[1], e[2])
				f.exec(`INSERT INTO paperboat.peer_network_identities(user_id,endpoint_id,role,machine_id,endpoint_generation,machine_generation,key_generation,wireguard_public_key,quic_certificate_fingerprint,virtual_address,relay_revocation_generation,config_generation,created_at,updated_at)
VALUES($1,$2,$3,CASE WHEN $3='machine' THEN $2 END,1,CASE WHEN $3='machine' THEN 1 ELSE 0 END,1,sha256(convert_to('wg'||$2,'UTF8')),sha256(convert_to('q'||$2,'UTF8')),
('100.74.'||(abs(hashtext($1))%250)||'.'||$4::int)::inet,1,40,now(),now())`, e[0], e[1], e[2], i+1)
			}
			f.exec(`INSERT INTO paperboat.user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,expires_at,state,helper_terminal_session_id,capabilities,operation_id)
SELECT 'control_plane_signed','ras_'||g||$2,$1,$2,$1,'cli_'||$2,'',now()+interval '1 hour','active','h_'||g||$2,ARRAY['exec'],'op'||g FROM generate_series(1,200) g`, own, f.admin)

			var generation uint64
			if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT generation FROM paperboat.teams WHERE team_id=$1`, f.team).Scan(&generation); err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithCancel(f.ctx)
			var load sync.WaitGroup
			for _, q := range []string{
				`UPDATE paperboat.peer_network_identities SET config_generation=config_generation+1 WHERE user_id=$1 AND role='machine' AND endpoint_id LIKE 'mown%'`,
				`UPDATE paperboat.user_machine_access_sessions SET state='revoked',revoked_at=now(),revocation_reason='operation_ended' WHERE id=(SELECT id FROM paperboat.user_machine_access_sessions WHERE user_id=$1 AND state='active' LIMIT 1)`,
			} {
				load.Go(func() {
					for ctx.Err() == nil {
						_, _ = f.store.SQL().ExecContext(ctx, q, f.admin)
						time.Sleep(300 * time.Millisecond)
					}
				})
			}
			err := leave(f, generation)
			stop()
			load.Wait()
			if err != nil {
				t.Fatal(err)
			}
			for endpoint, fenced := range map[string]bool{"cli_" + f.admin: true, own: true, f.runner: false, "cli_" + f.member: false} {
				var floor, config int64
				if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT relay_revocation_generation,config_generation FROM paperboat.peer_network_identities WHERE endpoint_id=$1`, endpoint).Scan(&floor, &config); err != nil {
					t.Fatal(err)
				}
				if fenced != (floor > 40) || floor > config {
					t.Errorf("%s: relay floor %d, configuration %d, want fenced %v", endpoint, floor, config, fenced)
				}
			}
		})
	}
}
