package containers

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestPrepareStorageMakesKeysOnce(t *testing.T) {
	dir := t.TempDir()
	keys, err := PrepareStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(storageKeysFile(dir))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(info, err)
	}
	again, err := PrepareStorage(dir)
	if after, _ := os.Stat(storageKeysFile(dir)); err != nil || again != keys || !after.ModTime().Equal(info.ModTime()) {
		t.Fatal("a second run changed the keys", err)
	}
	if len(keys.AccessKey) != 26 || !strings.HasPrefix(keys.AccessKey, "GK") || len(keys.SecretKey) != 64 {
		t.Fatal("Garage refuses keys of another form")
	}
	args := storageArgs(dir, "owner", false)
	joined := strings.Join(args, " ")
	if strings.Contains(joined, keys.SecretKey) || strings.Contains(joined, keys.rpcSecret) {
		t.Fatal("a secret is on the command line")
	}
	for _, want := range []string{"--read-only", "--cap-drop", "no-new-privileges", "--memory", "--env-file", storageImage} {
		if !slices.Contains(args, want) {
			t.Errorf("missing %s", want)
		}
	}
	got := keys.ServerSettings("files.example.test")
	if got["PAPERBOAT_DIAGNOSTICS_OBJECT_ENDPOINT"] != "https://files.example.test" || got["PAPERBOAT_DIAGNOSTICS_OBJECT_INTERNAL_ADDRESS"] != "127.0.0.1:3900" ||
		got["PAPERBOAT_DIAGNOSTICS_OBJECT_REGION"] != "garage" || got["PAPERBOAT_DIAGNOSTICS_OBJECT_FORCE_PATH_STYLE"] != "true" {
		t.Error(got)
	}
}

func TestOwnStorage(t *testing.T) {
	good := map[string]string{"PAPERBOAT_STORAGE_ENDPOINT": "s3.example.test", "PAPERBOAT_STORAGE_REGION": "eu-1",
		"PAPERBOAT_STORAGE_BUCKET": "boat", "PAPERBOAT_STORAGE_ACCESS_KEY": "abc", "PAPERBOAT_STORAGE_SECRET_KEY": "12345678"}
	read := func(m map[string]string) (map[string]string, error) {
		return OwnStorage(func(name string) (string, error) { return m[name], nil })
	}
	got, err := read(good)
	if err != nil || got["PAPERBOAT_DIAGNOSTICS_OBJECT_ENDPOINT"] != "https://s3.example.test" || got["PAPERBOAT_DIAGNOSTICS_OBJECT_FORCE_PATH_STYLE"] != "false" {
		t.Fatal(got, err)
	}
	if got, err := read(nil); got != nil || err != nil {
		t.Fatal("nothing set is no storage", got, err)
	}
	for field, value := range map[string]string{"ENDPOINT": "http://s3.example.test", "REGION": "a b", "BUCKET": "x",
		"PATH_STYLE": "yes", "ACCESS_KEY": "", "SECRET_KEY": "1234\n5678"} {
		bad := map[string]string{}
		for k, v := range good {
			bad[k] = v
		}
		bad["PAPERBOAT_STORAGE_"+field] = value
		if _, err := read(bad); err == nil || !strings.Contains(err.Error(), "PAPERBOAT_STORAGE_"+field) {
			t.Errorf("%s=%q: %v", field, value, err)
		}
	}
	if !KnownStorageSetting("PAPERBOAT_STORAGE_BUCKET") || KnownStorageSetting("PAPERBOAT_STORAGE_BUKET") {
		t.Error("known settings")
	}
}

// TestStorageIntegration starts Garage for deploy/test_selfhost_database.sh, which runs this as root.
func TestStorageIntegration(t *testing.T) {
	dir := os.Getenv("PB_IT_STORAGE")
	if dir == "" {
		t.Skip("deploy/test_selfhost_database.sh runs this")
	}
	keys, err := PrepareStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := StartStorage(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	name := StorageContainer(dir)
	id := func() string {
		out, err := docker(t.Context(), "inspect", "--format", "{{.Id}} {{.State.Running}}", name)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	first := id()
	if !strings.Contains(first, "true") {
		t.Fatal("not running", first)
	}
	if err := StartStorage(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	if second := id(); second != first {
		t.Fatal("the second start replaced the storage", first, second)
	}
	info, err := docker(t.Context(), "exec", name, "/garage", "bucket", "info", keys.Bucket)
	if err != nil || !strings.Contains(strings.ToLower(string(info)), "size") {
		t.Fatal(string(info), err)
	}
	if used, share, err := StorageUse(t.Context(), dir); err != nil || used != 0 || share < 1<<20 {
		t.Fatal("how full it is", used, share, err)
	}
	os.Stdout.WriteString("IT:NAME=" + name + "\nIT:ACCESS=" + keys.AccessKey + "\nIT:SECRET=" + keys.SecretKey + "\nIT:BUCKET=" + keys.Bucket + "\n")
}
