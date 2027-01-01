package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCollectNamesEveryLicenceAndRefusesAModuleWithout(t *testing.T) {
	root := t.TempDir()
	write := func(name, text string) {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("dep/LICENSE", "dep licence")
	write("dep/sub/x.go", "package sub")
	write("ours/LICENSE", "our own")
	write("ours/copied/LICENSE", "copied licence")
	write("bare/x.go", "package bare")
	write("extra.txt", "extra licence")
	entry := func(dir, path string, main bool) string {
		b, err := json.Marshal(pkg{Dir: filepath.Join(root, dir), Module: &module{Path: path, Dir: filepath.Join(root, strings.Split(dir, "/")[0]), Main: main}})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	listed := entry("dep/sub", "example.test/dep", false) + entry("ours/copied", "example.test/ours", true)
	text, err := collect([]byte(listed), []string{filepath.Join(root, "extra.txt")})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"dep licence", "copied licence", "extra licence"} {
		if !strings.Contains(string(text), want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(string(text), "our own") {
		t.Error("our own licence is not a third-party notice")
	}
	if _, err := collect([]byte(listed+entry("bare", "example.test/bare", false)), nil); err == nil || !strings.Contains(err.Error(), "example.test/bare") {
		t.Errorf("a module without a licence file: %v", err)
	}
}
