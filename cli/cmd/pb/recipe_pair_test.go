package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// pb pair pbr_… sends exactly the token to paperboatd's recipe-bind and starts no session itself.
func TestRecipePairBindsThroughTheService(t *testing.T) {
	token, _ := recipe.NewToken("")
	original := adminDo
	t.Cleanup(func() { adminDo = original })
	var got adminapi.Request
	adminDo = func(ctx context.Context, request adminapi.Request) (adminapi.Response, error) {
		got = request
		if _, ok := ctx.Deadline(); ok {
			t.Error("pb pair set its own deadline, shorter than recipe-bind's")
		}
		return adminapi.Response{OK: true}, nil
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL.Path)
	}))
	defer srv.Close()
	path, _ := browserLoginFixture(t, srv.URL)
	t.Setenv("PB_RECIPE", "")
	if _, err := runBrowserLogin(t, context.Background(), path, "pair", token.String()); err != nil {
		t.Fatal(err)
	}
	var args adminapi.RecipeBindArgs
	if got.Op != adminapi.OpRecipeBind || json.Unmarshal(got.Args, &args) != nil || args.Token != token.String() {
		t.Fatalf("sent %+v", got)
	}
}

// L14: pb pair --name reaches paperboatd's recipe-bind; --state-root cannot apply to a recipe pairing (the host
// child enrolls into the machine's own state) and is refused before anything is sent, never silently dropped.
func TestRecipePairForwardsNameAndRefusesStateRoot(t *testing.T) {
	token, _ := recipe.NewToken("")
	original := adminDo
	t.Cleanup(func() { adminDo = original })
	var sent []adminapi.Request
	adminDo = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		sent = append(sent, request)
		return adminapi.Response{OK: true}, nil
	}
	path, _ := browserLoginFixture(t, "https://api.example.test")
	t.Setenv("PB_RECIPE", "")
	if _, err := runBrowserLogin(t, t.Context(), path, "pair", "--name", "web-1", token.String()); err != nil {
		t.Fatal(err)
	}
	var args adminapi.RecipeBindArgs
	if len(sent) != 1 || json.Unmarshal(sent[0].Args, &args) != nil || args.Name != "web-1" || args.Token != token.String() {
		t.Fatalf("sent %+v", sent)
	}
	out, err := runBrowserLogin(t, t.Context(), path, "pair", "--state-root", "/tmp/elsewhere", token.String())
	if err == nil || !strings.Contains(err.Error()+out, "--state-root does not apply") || len(sent) != 1 {
		t.Fatalf("--state-root: err=%v out=%q sent %d", err, out, len(sent))
	}
}

// A recipe in a container without systemd pairs like on any Linux host: the token reaches paperboatd's recipe-bind
// instead of a no_systemd refusal (G-35 under the 12-04 model: Paperboat runs as whoever installs it).
func TestRecipePairWithoutSystemdBindsThroughTheService(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd exists only on Linux")
	}
	old := hostruntimecmd.NoSystemd
	hostruntimecmd.NoSystemd = func() bool { return true }
	t.Cleanup(func() { hostruntimecmd.NoSystemd = old })
	token, _ := recipe.NewToken("")
	original := adminDo
	t.Cleanup(func() { adminDo = original })
	var got adminapi.Request
	adminDo = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		got = request
		return adminapi.Response{OK: true}, nil
	}
	path, _ := browserLoginFixture(t, "https://api.example.test")
	t.Setenv("PB_RECIPE", "")
	out, err := runBrowserLogin(t, t.Context(), path, "pair", token.String())
	if err != nil || got.Op != adminapi.OpRecipeBind || strings.Contains(out, "no_systemd") || strings.Contains(out, "cannot pair") {
		t.Fatalf("recipe pair without systemd: err=%v sent=%+v out=%q", err, got, out)
	}
}

// G-34/G-35: in a container with no service running, pb pair from a recipe starts paperboatd (the container's one
// service), then binds. Before, the unanswered admin socket ended it with "start it with pb daemon start".
func TestRecipePairStartsTheContainerServiceWhenNoneRuns(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd exists only on Linux")
	}
	old := hostruntimecmd.NoSystemd
	hostruntimecmd.NoSystemd = func() bool { return true }
	t.Cleanup(func() { hostruntimecmd.NoSystemd = old })
	originalDo, originalStart := adminDo, startContainerSupervisor
	t.Cleanup(func() { adminDo, startContainerSupervisor = originalDo, originalStart })
	started := 0
	startContainerSupervisor = func(context.Context, string) error { started++; return nil }
	adminDo = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		if started == 0 {
			return adminapi.Response{}, adminapi.ErrUnavailable
		}
		return adminapi.Response{OK: true}, nil
	}
	token, _ := recipe.NewToken("")
	path, _ := browserLoginFixture(t, "https://api.example.test")
	t.Setenv("PB_RECIPE", "")
	if _, err := runBrowserLogin(t, t.Context(), path, "pair", token.String()); err != nil || started != 1 {
		t.Fatalf("recipe pair with no service: err=%v starts=%d", err, started)
	}
	// With systemd the service is the administrator's to start: nothing is started here.
	hostruntimecmd.NoSystemd = func() bool { return false }
	started = 0
	if _, err := runBrowserLogin(t, t.Context(), path, "pair", token.String()); !errors.Is(err, adminapi.ErrUnavailable) || started != 0 {
		t.Fatalf("recipe pair on a systemd host: err=%v starts=%d", err, started)
	}
}

func TestRecipePairRefusesBadInputAtOnce(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL.Path)
	}))
	defer srv.Close()
	path, _ := browserLoginFixture(t, srv.URL)
	t.Setenv("PB_RECIPE", "")
	out, err := runBrowserLogin(t, context.Background(), path, "pair", "pbr_short")
	if err == nil || !strings.Contains(err.Error()+out, "not a recipe token") {
		t.Fatalf("malformed: %v %s", err, out)
	}
	token, _ := recipe.NewToken("")
	if _, err := runBrowserLogin(t, context.Background(), path, "pair", token.String(), "--enrollment-token", "x"); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("both tokens: %v", err)
	}
	t.Setenv("PB_RECIPE", "garbage")
	if _, err := runBrowserLogin(t, context.Background(), path, "pair"); err == nil || !strings.Contains(err.Error(), "not a recipe token") {
		t.Fatalf("PB_RECIPE malformed: %v", err)
	}
}

func TestHostMachineNameSanitizesLikeBootstrap(t *testing.T) {
	for host, want := range map[string]string{"Manageds-Virtual-Machine.local": "manageds-virtual-machine", "rcp-l": "rcp-l", " macmini.lan ": "macmini", "Zoë's_Build.local": "zoes-build", "sjc20-bb714-d7aaf5ec-baae-493b-8fb5-238722e7a289-5A0ECA9C0E13.local": "sjc20-bb714-d7aaf5ec-baae-493b-8fb5-238722e7a289-5a0eca9c0e13"} {
		if got := hostMachineName(host); got != want {
			t.Fatalf("%q -> %q, want %q", host, got, want)
		}
	}
}

// A rotated token is refused with 401 recipe_replaced: pb pair says the token was replaced and which
// recipe to rotate, not that a session must log in again (F26-07 device check, Windows test machine).
func TestRecipePairNamesAReplacedToken(t *testing.T) {
	token, _ := recipe.NewToken("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"ok":false,"error":{"code":"recipe_replaced","message":"x","details":{"recipe":"ci","at":"2026-11-16T10:00:00Z"}}}`))
	}))
	defer srv.Close()
	_, err := api.StartRecipeSession(context.Background(), srv.URL, token, "l", "cli", "linux", srv.Client())
	got := commandFailureMessage(err, classifyCommandFailure(err))
	if !strings.Contains(got, "token was replaced") || !strings.Contains(got, "pb recipe rotate ci") {
		t.Fatalf("message = %q", got)
	}
}
