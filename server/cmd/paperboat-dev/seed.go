package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/devstack"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

const (
	adminEmail  = "admin@example.test"
	memberEmail = "member@example.test"
	devTeam     = "dev-team"
	devRegion   = "dev"
)

// people are the accounts of this checkout: signed up over the server's own routes at the first start, kept afterwards.
func (s *stack) people(ctx context.Context) (accounts, error) {
	a, err := readAccounts(s.dir)
	if err != nil || a.TOTPSecret != "" {
		return a, err
	}
	say("dev", "making the first accounts and sample data")
	store, err := db.Open(databaseConfig(s.dsn))
	if err != nil {
		return a, err
	}
	defer store.Close()
	a.AdminEmail, a.AdminPassword, a.MemberEmail, a.MemberPassword = adminEmail, password(), memberEmail, password()
	up, err := devstack.SignUp(ctx, store, client, "http://"+serverAddress, s.console(), s.admin(), devstack.People{AdminEmail: a.AdminEmail, AdminPassword: a.AdminPassword,
		MemberEmail: a.MemberEmail, MemberPassword: a.MemberPassword, TeamID: devTeam, TeamName: "Development"})
	if err != nil {
		return a, err
	}
	if err := samples(ctx, store, up); err != nil {
		return a, fmt.Errorf("sample data: %w", err)
	}
	if _, err := up.Admin.Operate(ctx, http.MethodPost, "/v1/admin/regions/"+devRegion+"/create", devRegion, map[string]any{"revision": 0, "display_name": "Development"}); err != nil {
		return a, err
	}
	a.TOTPSecret = up.TOTPSecret
	return a, a.save(s.dir)
}

// password is short enough to type and good enough for a server others can reach.
func password() string {
	text := strings.ToLower(rand.Text())
	return text[:5] + "-" + text[5:10] + "-" + text[10:15]
}

// samples keep the pages from being empty: an open invitation, an announcement, and two machines that were never there, which
// no route can make.
func samples(ctx context.Context, store *db.DB, up devstack.SignedUp) error {
	if _, err := up.Owner.Invite(ctx, "/v1/teams/"+devTeam, "invited@example.test"); err != nil {
		return err
	}
	if _, err := up.Admin.Operate(ctx, http.MethodPost, "/v1/admin/announcements", "announcements", map[string]any{"kind": "notice", "audience_kind": "all",
		"title": "This is a development server", "body": "The machines called sample- are only rows in the database."}); err != nil {
		return err
	}
	_, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines(id,user_id,owner_team_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,last_seen_at)
 SELECT m.id,u.id,m.team,m.id,m.alias,m.platform,m.architecture,'/home/dev','offline','released',now()-interval '3 hours'
 FROM paperboat.users u, (VALUES ('machine_sample_laptop',NULL,'sample-laptop','darwin','arm64'),('machine_sample_server',$2,'sample-server','linux','amd64')) m(id,team,alias,platform,architecture)
 WHERE u.primary_email=$1`, adminEmail, devTeam)
	return err
}

// startNode starts the node. A new one, or one whose address or names changed, first joins the server as with the admin panel's
// install line.
func (s *stack) startNode(ctx context.Context, a accounts) error {
	if s.publicCertificates() {
		say("dev", "waiting for the certificate of %s (the first one takes some minutes)", s.name("api"))
	}
	if err := await(ctx, 15*time.Minute, "no certificate for "+s.name("api"), func() error { return s.handshake(ctx, proxyAddress(), s.name("api")) }); err != nil {
		return err
	}
	settings := filepath.Join(s.dir, "node.json")
	start := func() {
		s.node = s.start(ctx, "node", syscall.SIGTERM, func() *exec.Cmd { return s.nodeCommand(settings) })
	}
	node := fmt.Sprint(s.address, " ", s.nodeListen(), " ", s.publicCertificates())
	if a.Node == node {
		start()
	} else {
		if err := s.join(ctx, &a, settings, start); err != nil {
			return fmt.Errorf("add the node: %w", err)
		}
		a.Node = node
		if err := a.save(s.dir); err != nil {
			return err
		}
	}
	return await(ctx, 5*time.Minute, "the node does not serve", func() error {
		return s.handshake(ctx, netip.AddrPortFrom(s.address, 443).String(), "probe."+s.name("runtime"))
	})
}

func (s *stack) join(ctx context.Context, a *accounts, settings string, start func()) error {
	admin, err := s.signIn(ctx, *a)
	if err != nil {
		return err
	}
	if err := removeNodes(ctx, admin); err != nil {
		return err
	}
	if err := os.RemoveAll(s.nodeState()); err != nil {
		return err
	}
	a.NodeNumber++ // the ID of a removed node is not given again
	if err := a.save(s.dir); err != nil {
		return err
	}
	const name = "Development"
	token, err := devstack.JoinLine(ctx, admin, devRegion, fmt.Sprint(a.NodeNumber), name)
	if err != nil {
		return err
	}
	n := devstack.Node{Name: name, Region: devRegion, EndpointHost: s.address.String(), Address: s.address.String(), Listen: s.nodeListen(),
		TunnelTCP: edgeports.CarrierTCP, TunnelQUIC: edgeports.CarrierQUIC, RelayTCP: edgeports.RelayWSS, RelayQUIC: edgeports.RelayQUIC,
		TunnelDomain: s.name("tunnel"), RuntimeDomain: s.name("runtime"), ControlCA: filepath.Join(s.certificates(), "ca.pem")}
	if s.publicCertificates() {
		n.ControlCA = ""
		if n.EndpointHost, err = devstack.EndpointHost(ctx, admin, token); err != nil {
			return err
		}
	}
	raw, err := n.Settings()
	if err != nil {
		return err
	}
	if err := os.WriteFile(settings, raw, 0o600); err != nil {
		return err
	}
	start()
	claim := filepath.Join(s.nodeState(), "claim.json")
	if err := await(ctx, time.Minute, "the node does not start", func() error { _, err := os.Stat(claim); return err }); err != nil {
		return err
	}
	return await(ctx, time.Minute, "the server does not take the node", func() error { return devstack.Join(ctx, admin, token, claim) })
}

// signIn signs the admin in to the admin panel. A code works once, so one that was just used is followed by the next.
func (s *stack) signIn(ctx context.Context, a accounts) (*devstack.Browser, error) {
	admin := &devstack.Browser{API: "http://" + serverAddress, Origin: s.admin(), Client: client, Cookies: map[string]string{}}
	opened, err := admin.Call(ctx, http.MethodPost, "/v1/operator/login", map[string]any{"email": a.AdminEmail, "password": a.AdminPassword})
	if err != nil {
		return nil, err
	}
	admin.OperatorCSRF, _ = opened["csrf_token"].(string)
	spent := ""
	return admin, await(ctx, time.Minute, "sign in to the admin panel", func() error {
		code, err := a.code()
		if err != nil {
			return err
		}
		if code == spent {
			return errors.New("the authenticator code was used already")
		}
		spent = code
		full, err := admin.Call(ctx, http.MethodPost, "/v1/operator/mfa/verify", map[string]any{"code": code})
		if err == nil {
			admin.OperatorCSRF, _ = full["csrf_token"].(string)
		}
		return err
	})
}

// removeNodes removes the nodes of earlier addresses. The server keeps its last serving node, so one that just stopped goes
// once it counts as gone.
func removeNodes(ctx context.Context, admin *devstack.Browser) error {
	return await(ctx, 3*time.Minute, "remove the node of the earlier address", func() error {
		answer, err := admin.Call(ctx, http.MethodGet, "/v1/admin/selfhost/servers", nil)
		if err != nil {
			return err
		}
		items, _ := answer["items"].([]any)
		for _, item := range items {
			server, _ := item.(map[string]any)
			id, _ := server["server_id"].(string)
			if _, err := admin.Operate(ctx, http.MethodDelete, "/v1/admin/selfhost/servers/"+id, id, nil); err != nil {
				return err
			}
		}
		return nil
	})
}

// handshake checks that address serves a trusted certificate for name.
func (s *stack) handshake(ctx context.Context, address, name string) error {
	var roots *x509.CertPool // the system's
	if !s.publicCertificates() {
		raw, err := os.ReadFile(filepath.Join(s.certificates(), "ca.pem"))
		if err != nil {
			return err
		}
		roots = x509.NewCertPool()
		roots.AppendCertsFromPEM(raw)
	}
	dialer := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: &tls.Config{RootCAs: roots, ServerName: name, MinVersion: tls.VersionTLS12}}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	return conn.Close()
}
