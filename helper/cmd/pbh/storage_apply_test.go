package main

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

// The server is given the storage pbh runs, and a check makes nothing.
func TestTheServerGetsItsFileStorage(t *testing.T) {
	dir := t.TempDir()
	c := containers.ServerConfig{Domain: "boat.example.test", Storage: true}
	extra := map[string]string{}
	if err := addStorage(dir, c, true, extra); err != nil || len(extra) != 0 {
		t.Fatalf("a check: %v %v", err, extra)
	}
	if err := addStorage(dir, c, false, extra); err != nil || extra["PAPERBOAT_DIAGNOSTICS_OBJECT_ENDPOINT"] != "https://s3.boat.example.test" {
		t.Fatalf("storage here: %v %v", err, extra)
	}
	key := extra["PAPERBOAT_DIAGNOSTICS_SECRET_KEY"]
	if err := addStorage(dir, c, false, extra); err != nil || key == "" || extra["PAPERBOAT_DIAGNOSTICS_SECRET_KEY"] != key {
		t.Fatalf("a second apply makes another key: %v", err)
	}
	c.Storage, extra = false, map[string]string{}
	if err := addStorage(dir, c, false, extra); err != nil || len(extra) != 0 {
		t.Errorf("no storage here: %v %v", err, extra)
	}
}
