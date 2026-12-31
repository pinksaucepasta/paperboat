package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

const (
	ownVersion  = "2026.12.30.1"
	hostVersion = "2026.12.23.3"
	newVersion  = "2026.12.31.1"
)

// joinFixture is an official pb on a computer that belongs nowhere, and a server that names newVersion.
type joinFixture struct {
	server   *httptest.Server
	named    string
	own      string // the server discovery names for the installer; "" on Paperboat's own
	service  func(adminapi.Request) (adminapi.Response, error)
	asked    []string // versions asked of the service
	elevated [][]string
	restarts int
}

func newJoinFixture(t *testing.T) *joinFixture {
	t.Helper()
	f := &joinFixture{named: newVersion, own: "https://api.example.test"}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/client/update-policy":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"schema": "paperboat.client-update-policy/v1", "revision": 0, "server_version": f.named}})
		case "/v1/client-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"version": "1", "installer_base_url": "https://get.example.test", "installer_server_url": f.own, "machines_url": "https://console.example.test/machines"}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.server.Close)
	previous := [2]string{buildinfo.Version, buildinfo.DefaultReleaseURL}
	registered, call, elevate, restart := registeredServer, adminCall, runElevated, restartJoined
	t.Cleanup(func() {
		buildinfo.Version, buildinfo.DefaultReleaseURL = previous[0], previous[1]
		registeredServer, adminCall, runElevated, restartJoined = registered, call, elevate, restart
	})
	buildinfo.Version, buildinfo.DefaultReleaseURL = ownVersion, "https://releases.example.test"
	t.Setenv(joinedVersionEnv, "")
	registeredServer = func() (string, error) { return "", nil }
	f.service = func(request adminapi.Request) (adminapi.Response, error) {
		if request.Op == adminapi.OpJoinVersion {
			return adminapi.Response{OK: true, Result: json.RawMessage(`{"result":"restarting","at":"2026-12-30T10:00:00Z"}`)}, nil
		}
		return adminapi.Response{OK: true, Result: json.RawMessage(`{"version":"` + newVersion + `","last":{"result":"updated","to":"` + newVersion + `","at":"2026-12-30T10:01:00Z"}}`)}, nil
	}
	adminCall = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		if request.Op == adminapi.OpJoinVersion {
			var args adminapi.JoinVersionArgs
			_ = json.Unmarshal(request.Args, &args)
			f.asked = append(f.asked, args.Version)
		}
		return f.service(request)
	}
	runElevated = func(_ context.Context, args []string) error { f.elevated = append(f.elevated, args); return nil }
	restartJoined = func(context.Context, string, []string) error { f.restarts++; return nil }
	return f
}

func (f *joinFixture) join(t *testing.T) string {
	t.Helper()
	var out bytes.Buffer
	if err := takeServerVersion(t.Context(), &out, f.server.URL); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestJoiningTakesTheServersVersionFirst(t *testing.T) {
	f := newJoinFixture(t)
	out := f.join(t)
	if !strings.Contains(out, "This server runs "+newVersion+". Installing that version of pb first.") || !slices.Equal(f.asked, []string{newVersion}) || f.restarts != 1 {
		t.Fatalf("asked %v, restarts %d:\n%s", f.asked, f.restarts, out)
	}
	// The pb started next is told; it never asks for the same version again.
	if f.join(t); f.restarts != 1 {
		t.Fatal("asked twice for one version")
	}
}

func TestJoiningAsksForAnAdministratorWithItsOwnCommand(t *testing.T) {
	f := newJoinFixture(t)
	f.service = func(adminapi.Request) (adminapi.Response, error) {
		return adminapi.Response{}, &adminapi.RoleError{Need: adminapi.RoleAdmin}
	}
	f.join(t)
	if len(f.elevated) != 1 || !slices.Equal(f.elevated[0], []string{joinVersionCommandName, newVersion}) || f.restarts != 1 {
		t.Fatalf("elevated %v, restarts %d", f.elevated, f.restarts)
	}
}

func TestJoiningGoesOnWithTheOldPBWhenItCannotChange(t *testing.T) {
	refused := &adminclient.Refusal{Message: "This needs an administrator.", Cause: &adminapi.RoleError{Need: adminapi.RoleAdmin}}
	for name, test := range map[string]struct {
		service func(adminapi.Request) (adminapi.Response, error)
		elevate error
		want    []string
	}{
		"no service": {service: func(adminapi.Request) (adminapi.Response, error) {
			return adminapi.Response{}, adminapi.ErrUnavailable
		}, want: []string{"PB_VERSION='" + newVersion + "'"}},
		"no administrator": {service: func(adminapi.Request) (adminapi.Response, error) {
			return adminapi.Response{}, &adminapi.RoleError{Need: adminapi.RoleAdmin}
		}, elevate: refused, want: []string{"This needs an administrator.", "PB_VERSION='" + newVersion + "'"}},
		"it did not start": {service: func(request adminapi.Request) (adminapi.Response, error) {
			if request.Op == adminapi.OpJoinVersion {
				return adminapi.Response{Result: json.RawMessage(`{"result":"restarting","at":"2026-12-30T10:00:00Z"}`)}, nil
			}
			return adminapi.Response{Result: json.RawMessage(`{"version":"` + ownVersion + `","last":{"result":"rolled_back","to":"` + newVersion + `","at":"2026-12-30T10:01:00Z","error":"not ready"}}`)}, nil
		}, want: []string{"back on " + ownVersion, "not ready"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newJoinFixture(t)
			f.service = test.service
			runElevated = func(context.Context, []string) error { return test.elevate }
			out := f.join(t)
			for _, want := range append(test.want, "Going on with pb "+ownVersion+".") {
				if !strings.Contains(out, want) {
					t.Errorf("lacks %q:\n%s", want, out)
				}
			}
			if f.restarts != 0 {
				t.Error("started another pb")
			}
		})
	}
}

func TestJoiningLeavesPBAlone(t *testing.T) {
	for name, change := range map[string]func(*joinFixture){
		"the computer belongs to a server": func(*joinFixture) {
			registeredServer = func() (string, error) { return "https://other.example.test", nil }
		},
		"the server names none": func(f *joinFixture) { f.named = "" },
		"the same version":      func(f *joinFixture) { f.named = ownVersion },
		"a build of one's own":  func(*joinFixture) { buildinfo.Version = "dev-1234" },
		"no release source":     func(*joinFixture) { buildinfo.DefaultReleaseURL = "" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newJoinFixture(t)
			change(f)
			if out := f.join(t); out != "" || len(f.asked) != 0 || f.restarts != 0 {
				t.Fatalf("asked %v, restarts %d, said %q", f.asked, f.restarts, out)
			}
		})
	}
}

// A pb newer than the server keeps its version and says so, on a computer that belongs nowhere and on one that belongs.
func TestJoiningAnOlderServerKeepsTheNewerPB(t *testing.T) {
	for _, belongs := range []string{"", "https://other.example.test"} {
		f := newJoinFixture(t)
		f.named = hostVersion
		registeredServer = func() (string, error) { return belongs, nil }
		out := f.join(t)
		if out != "pb "+ownVersion+" is newer than your server ("+hostVersion+"). Ask your admin to update it.\n" || len(f.asked) != 0 || f.restarts != 0 {
			t.Fatalf("asked %v, restarts %d, said %q", f.asked, f.restarts, out)
		}
		f.own = "" // Paperboat's own server while a release goes out
		if out := f.join(t); out != "" || len(f.asked) != 0 || f.restarts != 0 {
			t.Fatalf("Paperboat's own server: asked %v, restarts %d, said %q", f.asked, f.restarts, out)
		}
	}
}

// A failure an older server can cause is shown as it is, with one sentence more; another failure is not.
func TestAFailureOnAnOlderServerSaysSo(t *testing.T) {
	status, code := http.StatusBadRequest, "validation_failed"
	named := hostVersion
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/client/update-policy" {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"schema": "paperboat.client-update-policy/v1", "revision": 0, "server_version": named}})
			return
		}
		if r.URL.Path == "/v1/client-configuration" {
			_, _ = w.Write([]byte(`{"data":{"version":"1","machines_url":"https://console.example.test/machines","installer_server_url":"https://api.example.test"}}`))
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":{"code":"` + code + `","message":"x"}}`))
	}))
	defer server.Close()
	root := t.TempDir()
	path := filepath.Join(root, "config.json")
	writeTestProfile(t, root, path, server.URL)
	previous := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = previous })
	buildinfo.Version = ownVersion
	want := "pb " + ownVersion + " is newer than your server (" + hostVersion + "). Ask your admin to update it."
	for _, test := range []struct {
		status      int
		code, named string
		said        bool
	}{
		{http.StatusBadRequest, "validation_failed", hostVersion, true},
		{http.StatusNotFound, serverfeature.MissingCode, hostVersion, true},
		{http.StatusForbidden, "forbidden", hostVersion, false},
		{http.StatusBadRequest, "validation_failed", ownVersion, false}, // the admin updated it since: asked again, not remembered
	} {
		status, code, named = test.status, test.code, test.named
		for _, args := range [][]string{{"team", "list"}, {"team", "list", "--json"}} {
			var stdout, stderr bytes.Buffer
			if run(t.Context(), append([]string{"--config", path}, args...), &stdout, &stderr) == 0 {
				t.Fatalf("%+v succeeded", test)
			}
			if out := stdout.String() + stderr.String(); strings.Count(out, want) != map[bool]int{true: 1}[test.said] {
				t.Errorf("%+v %v:\n%s", test, args, out)
			}
		}
	}
}

func TestStartedAgainWithoutFresh(t *testing.T) {
	if got := withoutFresh([]string{"login", "--fresh", "--fresh=true", "--server", "x"}); !slices.Equal(got, []string{"login", "--server", "x"}) {
		t.Fatalf("args = %v", got)
	}
}

func TestGoingToTheServersVersionAsksBeforeGoingDown(t *testing.T) {
	previous := adminDo
	t.Cleanup(func() { adminDo = previous })
	confirmedUpdate(t, hostVersion)
	var agreed []string
	adminDo = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		var args adminapi.ToServerVersionArgs
		_ = json.Unmarshal(request.Args, &args)
		agreed = append(agreed, args.Agreed)
		result := "older"
		if args.Agreed != "" {
			result = "restarting"
		}
		return adminapi.Response{Result: json.RawMessage(`{"result":"` + result + `","from":"` + ownVersion + `","to":"` + hostVersion + `"}`)}, nil
	}
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"update", "--to-server-version"}, &stdout, &stderr); code == 0 || !slices.Equal(agreed, []string{""}) {
		t.Fatalf("without a terminal: code %d, agreed %q\n%s", code, agreed, stderr.String())
	}
	agreed = nil
	if code := run(t.Context(), []string{"update", "--to-server-version", "--yes"}, &stdout, &stderr); code != 0 || !slices.Equal(agreed, []string{"", hostVersion}) || !strings.Contains(stdout.String(), "to "+hostVersion) {
		t.Fatalf("with --yes: code %d, agreed %q\n%s%s", code, agreed, stdout.String(), stderr.String())
	}
}

func TestWhatTheServersVersionMeansInWords(t *testing.T) {
	for want, raw := range map[string]string{
		"pb 2 is newer than your server (1) and stays as it is.":                   `{"result":"newer","from":"2","to":"1"}`,
		"Your server cannot be reached. Last known version: 2, already installed.": `{"result":"up_to_date","from":"2","to":"2","server_silent":true}`,
		"This server names no version. pb stays on 2.":                             `{"result":"no_version","from":"2"}`,
	} {
		if got := updateResultSentence(adminapi.OpUpdateNow, json.RawMessage(raw)); got != want {
			t.Errorf("%s: %q", raw, got)
		}
	}
	for want, status := range map[string]adminUpdateStatus{
		"Waiting for an open SSH session":             {State: "held", Held: "ssh stream", LatestVersion: "2"},
		"Update needed: 2":                            {State: "needed", LatestVersion: "2"},
		"Update waiting: 2":                           {State: "waiting", LatestVersion: "2"},
		"1 was withdrawn. Your admin must update the": {State: "withdrawn", ServerVersion: "1"},
		"names a version of pb that does not exist":   {State: "unknown"},
	} {
		if got := updateStateText(status); !strings.Contains(got, want) {
			t.Errorf("%+v: %q", status, got)
		}
	}
}

func TestAServerWithoutWhatPBNeeds(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"` + serverfeature.MissingCode + `","message":"x"}}`))
	}))
	defer server.Close()
	client := api.New(server.URL, config.Credential{AccessToken: "a", TokenType: "Bearer"}, server.Client())
	_, needed := client.Me(t.Context())
	_, optional := client.ListTeams(t.Context())
	for _, err := range []error{needed, optional} {
		if message := userFacingError(err); !strings.HasPrefix(message, "This server does not have this.") {
			t.Errorf("%q (%v)", message, err)
		}
	}
}

// A computer that belongs to another server is only signed in: nothing asks to add it, and the text says where it stays.
func TestLoginOnAComputerThatBelongsElsewhereOnlySignsIn(t *testing.T) {
	previous := registeredServer
	t.Cleanup(func() { registeredServer = previous })
	registeredServer = func() (string, error) { return "https://api.other.example.test", nil }
	f := &loginDeviceFixture{}
	srv := loginDeviceServer(t, f)
	ctx := loginDeviceContext(t, srv, func(d *authDependencies) {
		d.localMachineID = func(*config.Config) (string, error) { return "", nil }
		d.pairLoginDevice = func(*command.Context, string, *config.LoginEnrollment) error {
			return errors.New("tried to add the computer")
		}
	})
	path, _ := browserLoginFixture(t, srv.URL)
	for range 2 { // the second finds the sign-in and asks nothing
		out, err := runBrowserLogin(t, ctx, path, "login", "--no-browser")
		if err != nil || !strings.Contains(out, "This computer still belongs to api.other.example.test and keeps its pb version.") {
			t.Fatalf("login: %v\n%s", err, out)
		}
	}
	if f.authorize["enroll"] != nil || f.authorize["enrolled_machine_id"] != nil {
		t.Fatalf("authorize body = %v", f.authorize)
	}
}
