package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A new root starts a repository with its own online key, and refuses any other.
func TestNewRootStartsARepository(t *testing.T) {
	t.Setenv("PAPERBOAT_TUF_CI", "1")
	dir := t.TempDir()
	keys, other := filepath.Join(dir, "keys"), filepath.Join(dir, "other")
	for _, out := range []string{keys, other} {
		if err := run([]string{"new-root", "-out", out}); err != nil {
			t.Fatal(err)
		}
	}
	if err := run([]string{"new-root", "-out", keys}); err == nil {
		t.Fatal("new-root replaced existing keys")
	}
	online := func(from string) {
		seed, err := os.ReadFile(filepath.Join(from, "online.key"))
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("PAPERBOAT_TUF_ONLINE_KEY", string(seed))
	}
	root := filepath.Join(keys, "root.json")
	online(other)
	if err := run([]string{"init", "-repository", filepath.Join(dir, "refused"), "-trusted-root", root}); err == nil {
		t.Fatal("init accepted an online key the root does not name")
	}
	online(keys)
	repo := filepath.Join(dir, "repo")
	if err := run([]string{"init", "-repository", repo, "-trusted-root", root}); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"validate-signers", "-repository", repo, "-trusted-root", root}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"root.key", "online.key"} {
		info, err := os.Stat(filepath.Join(keys, name))
		if err != nil || info.Mode().Perm() != 0o600 && os.PathSeparator == '/' {
			t.Fatalf("%s: %v %v", name, info, err)
		}
	}
}
