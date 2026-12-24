package containers

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeRegistryDocker answers `login` with what refuse says and records every call, its standard input and its configuration.
func fakeRegistryDocker(t *testing.T, refuse bool) (record string) {
	t.Helper()
	bin := t.TempDir()
	record = filepath.Join(bin, "record")
	exit := "0"
	if refuse {
		exit = "1"
	}
	script := "#!/bin/sh\necho \"$@\" >> " + record + "\ncase \"$*\" in *login*) echo \"stdin $(cat)\" >> " + record +
		"; cat \"$2/config.json\" >> " + record + "; ls -ld \"$2\" | cut -c1-10 >> " + record + "; exit " + exit + ";; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("TMPDIR", t.TempDir())
	return record
}

func TestARegistryLoginIsUsedForOnePullAndLeavesNothing(t *testing.T) {
	record := fakeRegistryDocker(t, false)
	login := &RegistryLogin{User: "reader", Token: "read-only-token"}
	if err := login.pull(t.Context(), "registry.example.test/paperboat/server-ee:1@sha256:abc"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	config := strings.Fields(lines[0])[1]
	want := []string{"--config " + config + " login --username reader --password-stdin registry.example.test", "stdin read-only-token",
		`{"auths":{"registry.example.test":{}}}drwx------`, "--config " + config + " pull registry.example.test/paperboat/server-ee:1@sha256:abc"}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("docker calls:\n%s", data)
	}
	if _, err := os.Stat(config); !os.IsNotExist(err) {
		t.Fatalf("the login is still on the disk: %v", err)
	}
}

func TestARefusedRegistryLoginPullsNothing(t *testing.T) {
	record := fakeRegistryDocker(t, true)
	if err := (&RegistryLogin{User: "reader", Token: "old"}).pull(t.Context(), "registry.example.test/server:1"); !errors.Is(err, ErrRegistryLogin) {
		t.Fatalf("got %v", err)
	}
	if data, _ := os.ReadFile(record); strings.Contains(string(data), " pull ") {
		t.Fatalf("pulled after a refused login:\n%s", data)
	}
}

func TestTheRegistryOfAnImage(t *testing.T) {
	for image, want := range map[string]string{"caddy:2@sha256:abc": "docker.io", "library/caddy:2": "docker.io", "registry.example.test/a/b:1": "registry.example.test",
		"127.0.0.1:5000/a": "127.0.0.1:5000", "localhost/a": "localhost"} {
		if got := imageRegistry(image); got != want {
			t.Errorf("%s: %s", image, got)
		}
	}
}

func TestTheLoginOfAKilledPullIsRemoved(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	left, busy := filepath.Join(os.TempDir(), registryLoginDir+"1"), filepath.Join(os.TempDir(), registryLoginDir+"2")
	for _, dir := range []string{left, busy} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(left, old, old); err != nil {
		t.Fatal(err)
	}
	RemoveStaleLogins()
	if _, err := os.Stat(left); err == nil {
		t.Error("the login of a killed pull stayed")
	}
	if _, err := os.Stat(busy); err != nil {
		t.Error("the login of a running pull was removed")
	}
}
