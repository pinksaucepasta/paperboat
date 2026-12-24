package bootstrap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestProductionTUFRepository(t *testing.T) {
	repositoryURL := os.Getenv("PAPERBOAT_TEST_TUF_REPOSITORY_URL")
	if repositoryURL == "" {
		t.Skip("PAPERBOAT_TEST_TUF_REPOSITORY_URL is not set")
	}
	version := os.Getenv("PAPERBOAT_TEST_TUF_VERSION")
	if version == "" {
		t.Fatal("PAPERBOAT_TEST_TUF_VERSION is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	root := t.TempDir()
	index, err := fetchVerifiedReleaseIndex(ctx, repositoryURL, filepath.Join(root, "index"), nil, time.Now().UTC(), runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	if index.Version != version {
		t.Fatalf("signed release index version=%q, want %q", index.Version, version)
	}
	pbTarget, ok := index.Component("pb")
	if !ok {
		t.Fatal("signed release index has no pb component")
	}
	found, err := FetchVerifiedVersion(ctx, repositoryURL, filepath.Join(root, "index"), version, true, nil, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	pbPath, err := DownloadVerifiedVersion(ctx, repositoryURL, filepath.Join(root, "component"), found, nil)
	if err != nil {
		t.Fatal(err)
	}
	pbBody, err := os.ReadFile(pbPath)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(pbBody)
	if pbTarget.SHA256 != hex.EncodeToString(digest[:]) || pbTarget.Length != int64(len(pbBody)) {
		t.Fatal("signed pb component does not match its download")
	}
}
