package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// Going back to an older server is allowed only when every migration it predates is a pre-deployment one (the old
// server runs beside those by design); a post-deployment one needs a passing schema-skew check.
func TestRollbackAllowedOnlyAcrossPreDeploymentMigrations(t *testing.T) {
	for name, tc := range map[string]struct {
		next, serving containers.ServerSchema
		want          bool
	}{
		"forward upgrade":                      {containers.ServerSchema{Database: 10, Image: 12}, containers.ServerSchema{}, true},
		"same schema":                          {containers.ServerSchema{Database: 10, Image: 10}, containers.ServerSchema{}, true},
		"back across pre-deploy only":          {containers.ServerSchema{Database: 12, Image: 10}, containers.ServerSchema{Image: 12, PostDeploy: []int64{9, 13}}, true},
		"back across a post-deploy":            {containers.ServerSchema{Database: 12, Image: 10}, containers.ServerSchema{Image: 12, PostDeploy: []int64{11}}, false},
		"post-deploy at the database's newest": {containers.ServerSchema{Database: 12, Image: 10}, containers.ServerSchema{Image: 12, PostDeploy: []int64{12}}, false},
		"no image knows the newest":            {containers.ServerSchema{Database: 14, Image: 10}, containers.ServerSchema{Image: 12}, false},
	} {
		if got := rollbackAllowed(tc.next, tc.serving); got != tc.want {
			t.Errorf("%s: rollbackAllowed = %v, want %v", name, got, tc.want)
		}
	}
}

func TestCheckServerUpgradeRefusesARollbackAcrossAPostDeployMigrationWithoutTheSkewCheck(t *testing.T) {
	in := serverInstall{existing: true, config: containers.ServerConfig{Images: containers.ServerImages{Server: "example.test/server:old"}}}
	next := containers.ServerSchema{Database: 12, Image: 10}
	serving := func() (containers.ServerSchema, error) {
		return containers.ServerSchema{Database: 12, Image: 12, PostDeploy: []int64{11}}, nil
	}
	err := checkServerUpgrade(in, next, serving)
	if err == nil || !errors.As(err, new(skewRefusal)) || !strings.Contains(err.Error(), "schema-skew") || !strings.Contains(err.Error(), "Nothing was changed") {
		t.Fatalf("checkServerUpgrade = %v, want a refusal naming the schema-skew check", err)
	}
	in.schemaSkewOK = true
	if err := checkServerUpgrade(in, next, serving); err != nil {
		t.Fatalf("with a passing schema-skew check: %v", err)
	}
	failing := func() (containers.ServerSchema, error) { return containers.ServerSchema{}, errors.New("no answer") }
	if err := checkServerUpgrade(serverInstall{existing: true}, containers.ServerSchema{Database: 5, Image: 7}, failing); err != nil {
		t.Fatalf("a forward upgrade asked the serving image: %v", err)
	}
}

// A setting the new version refuses stops install before anything changes: no file is written, the service is not
// touched, and the server's own reason is shown.
func TestServerUpgradeRefusedByTheNewServersConfigurationCheckChangesNothing(t *testing.T) {
	h := newServerHarness(t)
	if err := h.install(t.Context(), "example.test/server:1", false, containers.ServerConfig{}, installSecrets("sk_old")); err != nil {
		t.Fatal(err)
	}
	previous, _ := containers.LoadServerConfig(h.dir)
	before, _ := os.ReadFile(h.dir + "/" + containers.ServerConfigFile)
	restarts := h.count("restart")
	err := h.install(t.Context(), "example.test/server:refuse", true, previous, installSecrets("sk_new"))
	if err == nil || !strings.Contains(err.Error(), "PAPERBOAT_DOMAIN is required in production") || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("install = %v, want the server's refusal", err)
	}
	if after, _ := os.ReadFile(h.dir + "/" + containers.ServerConfigFile); string(after) != string(before) {
		t.Fatal("the configuration changed after a refused check")
	}
	if v, _ := containers.ReadServerSecret(h.dir, "workos-api-key"); v != "sk_old" {
		t.Fatalf("a secret changed after a refused check: %q", v)
	}
	if h.count("restart") != restarts {
		t.Fatalf("the service was restarted after a refused check: %v", h.calls)
	}
	if entries, _ := os.ReadDir(h.dir + "/server"); len(entries) > 0 {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "stage-") {
				t.Fatalf("the staged inputs were left behind: %s", e.Name())
			}
		}
	}
}

// An upgrade of an existing installation hands the service its rollout request; a first install does not need one.
func TestServerUpgradeAsksTheServiceForTheRollout(t *testing.T) {
	h := newServerHarness(t)
	if err := h.install(t.Context(), "example.test/server:1", false, containers.ServerConfig{}, installSecrets("sk_1")); err != nil {
		t.Fatal(err)
	}
	if h.count("schema example.test/server:1") != 1 {
		t.Fatalf("a first install did not check the server's configuration first: %v", h.calls)
	}
	previous, _ := containers.LoadServerConfig(h.dir)
	requested := false
	systemctl := systemctlCommand
	systemctlCommand = func(ctx context.Context, name string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "restart" {
			_, err := os.Stat(h.dir + "/server/upgrade.json")
			requested = err == nil
		}
		return systemctl(ctx, name, args...)
	}
	if err := h.install(t.Context(), "example.test/server:2", true, previous, installSecrets("sk_1")); err != nil {
		t.Fatal(err)
	}
	if !requested {
		t.Fatal("the service was restarted without the rollout request")
	}
	if _, err := os.Stat(h.dir + "/server/upgrade.json"); !os.IsNotExist(err) {
		t.Fatalf("the rollout request outlived the install: %v", err)
	}
}

func TestUpgradeFlagsTakeDefaultsFromTheSettingsFileAndFlagsWin(t *testing.T) {
	file := map[string]string{}
	parse := func(args ...string) (containers.UpgradeRequest, error) {
		values := valuesFlags{}
		for i := 0; i < len(args); i++ {
			name := strings.TrimPrefix(args[i], "--")
			if name == "force" || name == "short-stop" || name == "schema-skew-ok" {
				values[name] = "true"
				continue
			}
			i++
			values[name] = args[i]
		}
		return upgradeFromFlags(values, func(name string) string { return file[name] })
	}
	if r, err := parse(); err != nil || r.Hold != containers.DefaultUpgrade.Hold || len(r.Steps) != 3 || r.Force {
		t.Fatalf("defaults: %+v %v", r, err)
	}
	file[installation.UpgradeHold], file[installation.UpgradeSteps] = "10m", "10,50"
	if r, err := parse(); err != nil || r.Hold != 10*time.Minute || len(r.Steps) != 2 || r.Steps[1] != 50 {
		t.Fatalf("settings file: %+v %v", r, err)
	}
	if r, err := parse("--hold", "30s", "--steps", "1,2,3", "--force"); err != nil || r.Hold != 30*time.Second || len(r.Steps) != 3 || !r.Force {
		t.Fatalf("flags: %+v %v", r, err)
	}
	for _, bad := range [][]string{{"--steps", "50,25"}, {"--steps", "0"}, {"--steps", "100"}, {"--hold", "soon"}, {"--hold", "0s"}} {
		if _, err := parse(bad...); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}
