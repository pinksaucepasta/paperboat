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
