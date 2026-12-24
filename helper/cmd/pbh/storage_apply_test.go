package main

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

// The server's files go to the storage pbh runs or to the owner's S3, never to both, and a check makes nothing.
func TestTheServerGetsItsFileStorage(t *testing.T) {
	dir := t.TempDir()
	c := containers.ServerConfig{Domain: "boat.example.test", Storage: true}
	const own = "PAPERBOAT_STORAGE_ENDPOINT=s3.example.test\nPAPERBOAT_STORAGE_REGION=eu\nPAPERBOAT_STORAGE_BUCKET=boat\nPAPERBOAT_STORAGE_ACCESS_KEY=access\nPAPERBOAT_STORAGE_SECRET_KEY=secret-key\n"
	extra := map[string]string{}
	if err := addStorage(dir, c, parseSettings(t, ""), true, extra); err != nil || len(extra) != 0 {
		t.Fatalf("a check: %v %v", err, extra)
	}
	if err := addStorage(dir, c, parseSettings(t, ""), false, extra); err != nil || extra["PAPERBOAT_DIAGNOSTICS_OBJECT_ENDPOINT"] != "https://files.boat.example.test" {
		t.Fatalf("storage here: %v %v", err, extra)
	}
	key := extra["PAPERBOAT_DIAGNOSTICS_SECRET_KEY"]
	if err := addStorage(dir, c, parseSettings(t, ""), false, extra); err != nil || key == "" || extra["PAPERBOAT_DIAGNOSTICS_SECRET_KEY"] != key {
		t.Fatalf("a second apply makes another key: %v", err)
	}
	if err := addStorage(dir, c, parseSettings(t, own), false, extra); err == nil || !strings.Contains(err.Error(), "take one of them out") {
		t.Errorf("two storages: %v", err)
	}
	c.Storage, extra = false, map[string]string{}
	if err := addStorage(dir, c, parseSettings(t, own), false, extra); err != nil || extra["PAPERBOAT_DIAGNOSTICS_ACCESS_KEY"] != "access" || extra["PAPERBOAT_DIAGNOSTICS_OBJECT_INTERNAL_ADDRESS"] != "" {
		t.Errorf("own storage: %v %v", err, extra)
	}
	if err := addStorage(dir, c, parseSettings(t, own+"PAPERBOAT_STORAGE_BUKET=x\n"), false, extra); err == nil || !strings.Contains(err.Error(), "PAPERBOAT_STORAGE_BUKET") {
		t.Errorf("a typo: %v", err)
	}
}
