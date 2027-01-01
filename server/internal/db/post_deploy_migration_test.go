package db

import (
	"testing"
	"testing/fstest"

	"github.com/pressly/goose/v3"
)

func TestPostDeployPendingStopsBeforeMarkedMigration(t *testing.T) {
	files := fstest.MapFS{
		"migrations/1_a.sql": {Data: []byte("-- +goose Up\nSELECT 1;\n")},
		"migrations/2_b.sql": {Data: []byte(postDeployMarker + "\n-- +goose Up\nALTER TABLE t DROP COLUMN c;\n")},
		"migrations/3_c.sql": {Data: []byte("-- +goose Up\nSELECT 1;\n")},
	}
	goose.SetBaseFS(files)
	defer goose.SetBaseFS(migrationsFS)
	for version, want := range map[int64]bool{0: false, 1: true, 2: false, 3: false} {
		got, err := postDeployPending(files, version)
		if err != nil || got != want {
			t.Fatalf("after version %d: post-deploy pending = %v, %v; want %v", version, got, err, want)
		}
	}
}

// A new server starts before the first post-deployment migration that is pending, so everything it reads must come before it: a merge that
// numbers a later migration above one leaves the new server without that migration's tables and functions.
func TestPostDeployMigrationsComeLast(t *testing.T) {
	const released = 0 // the newest migration of the last release: later ones may stand above its post-deployment ones
	newest, post, err := ImageSchema()
	if err != nil {
		t.Fatal(err)
	}
	for i, version := range post {
		if version > released && version != newest-int64(len(post)-1-i) {
			t.Errorf("post-deployment migration %d is not among the last ones (newest %d): give it the highest number", version, newest)
		}
	}
}
