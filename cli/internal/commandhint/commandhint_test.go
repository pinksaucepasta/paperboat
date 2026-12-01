package commandhint

import (
	"errors"
	"testing"
)

func TestRewritePBCommandsNamesTheInstalledPath(t *testing.T) {
	got := rewritePBCommands("Machine pairing failed. Run pb doctor, then retry. Run `pb bugreport --upload` and share it.", "/Users/a/.local/bin/pb")
	want := "Machine pairing failed. Run /Users/a/.local/bin/pb doctor, then retry. Run `/Users/a/.local/bin/pb bugreport --upload` and share it."
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	if got := rewritePBCommands("Run `pb doctor`", "/Users/a b/pb"); got != "Run `'/Users/a b/pb' doctor`" {
		t.Fatalf("quoted: %q", got)
	}
}

func TestPBOnPathIs(t *testing.T) {
	missing := func(string) (string, error) { return "", errors.New("not found") }
	if pbOnPathIs("/x/pb", missing) {
		t.Fatal("pb missing from PATH must not count as on PATH")
	}
	if !pbOnPathIs("/x/pb", func(string) (string, error) { return "/x/pb", nil }) {
		t.Fatal("same path must count")
	}
	if pbOnPathIs("/x/pb", func(string) (string, error) { return "/usr/bin/pb", nil }) {
		t.Fatal("another pb on PATH must not count")
	}
}

func TestOnlyAnExecutableNamedPBIsRewritten(t *testing.T) {
	if namedPB("/tmp/go-build1/b001/pb.test") || namedPB("") {
		t.Fatal("test binaries and unknown executables must keep the hint text")
	}
	if !namedPB("/Users/a/.local/bin/pb") || !namedPB("/usr/local/bin/pb.exe") {
		t.Fatal("pb must be recognized")
	}
}
