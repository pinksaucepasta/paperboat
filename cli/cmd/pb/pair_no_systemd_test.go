package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// A container without systemd pairs like any machine, root included (user decision 12-04: Paperboat runs as
// whoever installs it): a token pairing goes on past the old no_systemd refusal and foreground hint.
func TestPairWithoutSystemdIsNotRefused(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd exists only on Linux")
	}
	old := hostruntimecmd.NoSystemd
	hostruntimecmd.NoSystemd = func() bool { return true }
	t.Cleanup(func() { hostruntimecmd.NoSystemd = old })
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", t.TempDir())
	command := pairCommand()
	command.PersistentFlags().String("server", "", "") // the root command's flag
	command.SetContext(withAuthDependencies(t.Context(), func(d *authDependencies) {
		d.pairBootstrap = func(context.Context, []string, io.Reader, io.Writer, io.Writer) int { return 1 }
	}))
	var stdout, stderr bytes.Buffer
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SetArgs([]string{"--json", "--enrollment-token", "SECRETTOKEN123"})
	err := command.Execute()
	text := stdout.String() + stderr.String()
	if err != nil {
		text += err.Error()
	}
	if strings.Contains(text, "no_systemd") || strings.Contains(text, "systemd") || strings.Contains(text, "daemon --foreground") {
		t.Fatalf("pair without systemd was refused: %q", text)
	}
}

// A recipe in a container without systemd pairs like on any Linux host: the recipe flow runs (its preflight is
// reached) instead of a no_systemd refusal (G-35 under the 12-04 model: Paperboat runs as whoever installs it).
func TestPairWithoutSystemdFromRecipeRunsTheRecipeFlow(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd exists only on Linux")
	}
	old := hostruntimecmd.NoSystemd
	hostruntimecmd.NoSystemd = func() bool { return true }
	t.Cleanup(func() { hostruntimecmd.NoSystemd = old })
	token, err := recipe.NewToken("")
	if err != nil {
		t.Fatal(err)
	}
	reached := errors.New("recipe preflight reached")
	ctx := withAuthDependencies(t.Context(), func(d *authDependencies) {
		d.localMachineID = func(*config.Config) (string, error) { return "", nil }
		d.recipeInstallPreflight = func(context.Context) error { return reached }
	})
	path, _ := browserLoginFixture(t, "https://api.example.test")
	t.Setenv("PB_RECIPE", "")
	out, err := runBrowserLogin(t, ctx, path, "pair", token.String())
	if !errors.Is(err, reached) || strings.Contains(out, "no_systemd") || strings.Contains(out, "cannot pair") {
		t.Fatalf("recipe pair without systemd: err=%v out=%q", err, out)
	}
}
