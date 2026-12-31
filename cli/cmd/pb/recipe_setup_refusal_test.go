package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recipeenv"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipeenroll"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

const recipeMachineExistsText = "a recipe install only adds new machines"

// P06-B B2: the server refuses to add an already registered machine to a recipe (409 recipe_machine_exists). pb setup
// shows that refusal itself, not "Machine setup did not finish... retry pb setup"; under a recipe pairing (--enroll-only)
// it hands the same sentence to the host child as recipeenroll's refusal line and exit code.
func TestSetupShowsTheServersRefusal(t *testing.T) {
	for name, tc := range map[string]struct {
		status       int
		answer, says string
	}{
		"already registered": {http.StatusConflict, `{"ok":false,"error":{"code":"recipe_machine_exists","message":"SERVER_TEXT"}}`, recipeMachineExistsText},
		"email not confirmed": {http.StatusForbidden, `{"ok":false,"error":{"code":"confirm_email_first","message":"SERVER_TEXT","details":{"email":"ada@example.test"}}}`,
			"Confirm your email first: sign in once with ada@example.test."},
	} {
		t.Run(name, func(t *testing.T) { setupShowsRefusal(t, tc.status, tc.answer, tc.says) })
	}
}

func setupShowsRefusal(t *testing.T, status int, answer, says string) {
	t.Helper()
	root := commandRuntimeTestRoot(t)
	stateRoot := filepath.Join(root, "identity")
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", stateRoot)
	t.Setenv("XDG_RUNTIME_DIR", root)
	t.Setenv("HOME", root) // setup makes ~/Paperboat/Inbox
	t.Setenv("USERPROFILE", root)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/v1/machines/setup" {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(answer))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	ctx := withInstallDependencies(t.Context(), func(d *installDependencies) {
		d.setupPrerequisites = func(context.Context) (uint16, error) { return 0, nil }
		d.setupBackend = func(*command.Context) (*api.Client, error) {
			return api.New(server.URL, config.Credential{AccessToken: "fixture-token"}, server.Client()), nil
		}
	})
	configPath := filepath.Join(root, "config.json")
	writeTestProfile(t, root, configPath, server.URL)
	run := func(extra ...string) (string, error) {
		var stdout bytes.Buffer
		cmd := newRootCommand()
		cmd.SetOut(&stdout)
		cmd.SetErr(io.Discard)
		cmd.SetArgs(append([]string{"--config", configPath, "setup", "--state-root", stateRoot, "--name", "studio"}, extra...))
		err := cmd.ExecuteContext(ctx)
		return stdout.String(), err
	}
	_, err := run()
	message := userFacingError(err)
	if err == nil || !strings.Contains(message, says) || strings.Contains(message, "retry `pb setup`") {
		t.Fatalf("setup failure shown as %q (%v)", message, err)
	}
	stdout, err := run("--enroll-only")
	var exit exitCodeError
	if !errors.As(err, &exit) || exit.code != recipeenroll.SetupRefusedExit {
		t.Fatalf("enroll-only setup = %v, want exit %d", err, recipeenroll.SetupRefusedExit)
	}
	var output recipeenroll.SetupOutput
	_, _ = output.Write([]byte(stdout))
	if got := output.Refusal(); !strings.Contains(got, says) || strings.Contains(got, "retry `pb setup`") {
		t.Fatalf("the host child reads %q from %q", got, stdout)
	}
}

// The refusal the host child read reaches pb pair through recipe-bind's answer (a recipeenv.NotKeptError, the
// service's failed answer) and is what pb pair prints.
func TestRecipePairShowsTheSetupRefusal(t *testing.T) {
	token, _ := recipe.NewToken("")
	original := adminDo
	t.Cleanup(func() { adminDo = original })
	refused := &recipeenv.NotKeptError{Message: "This machine is already registered in Paperboat; " + recipeMachineExistsText + ". Run `pb uninstall`, then the recipe install again.", Refused: true}
	adminDo = adminclient.Escalator{Call: func(context.Context, adminapi.Request) (adminapi.Response, error) {
		return adminapi.Response{Code: adminapi.CodeFailed, Error: refused.Error()}, &adminapi.Error{Code: adminapi.CodeFailed, Message: refused.Error()}
	}}.Do
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL.Path)
	}))
	defer srv.Close()
	path, _ := browserLoginFixture(t, srv.URL)
	t.Setenv("PB_RECIPE", "")
	_, err := runBrowserLogin(t, context.Background(), path, "pair", token.String())
	if message := userFacingError(err); !strings.Contains(message, recipeMachineExistsText) || strings.Contains(message, "retry") {
		t.Fatalf("pb pair printed %q (%v), want the refusal as is", message, err)
	}
}
