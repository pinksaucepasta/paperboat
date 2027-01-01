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
	got := keys.ServerSettings("s3.example.test")
	if got["PAPERBOAT_DIAGNOSTICS_OBJECT_ENDPOINT"] != "https://s3.example.test" || got["PAPERBOAT_DIAGNOSTICS_OBJECT_INTERNAL_ADDRESS"] != "127.0.0.1:3900" ||
		got["PAPERBOAT_DIAGNOSTICS_OBJECT_REGION"] != "garage" || got["PAPERBOAT_DIAGNOSTICS_FORCE_PATH_STYLE"] != "true" {
		t.Error(got)
	}
}

// pbh runs as root, and there the containers keep the users they always had; as anybody else (make dev) they are the caller's.
func TestContainerUsers(t *testing.T) {
	defer func(user, group func() int) { userID, groupID = user, group }(userID, groupID)
	dir := t.TempDir()
	run := func(id int) (storage, tracker string) {
		userID, groupID = func() int { return id }, func() int { return id }
		return strings.Join(storageArgs(dir, "owner", false), " "), strings.Join(trackerArgs(dir, "owner", "", false), " ")
	}
	if storage, tracker := run(0); !strings.Contains(storage, " --user 0:0 ") || strings.Contains(tracker, "--user") {
		t.Errorf("as root: %s\n%s", storage, tracker)
	}
	if storage, tracker := run(1001); !strings.Contains(storage, " --user 1001:1001 ") || !strings.Contains(tracker, " --user 1001:1001 ") {
		t.Errorf("as a user: %s\n%s", storage, tracker)
	}
}

// TestStorageIntegration starts Garage for helper/deploy/test-selfhost-database.sh, which runs this as root.
func TestStorageIntegration(t *testing.T) {
	dir := os.Getenv("PB_IT_STORAGE")
	if dir == "" {
		t.Skip("helper/deploy/test-selfhost-database.sh runs this")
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
