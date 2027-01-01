package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
)

func TestSendNamesAMissingSource(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-file.bin")
	_, err := filetransfer.Prepare([]string{missing}, automaticTransferLimits)
	got := missingSendSource(err, []string{missing})
	if !errors.Is(got, errUsage) || !strings.Contains(got.Error(), missing+" does not exist") {
		t.Fatalf("missing source error = %v, want a refusal naming %s", got, missing)
	}
	if !errors.Is(got, os.ErrNotExist) {
		t.Fatalf("the original error is lost: %v", got)
	}
	// A name the system refuses (Windows, several paths joined by commas) is named with the system's reason.
	joined := missing + "," + missing
	refused := &os.PathError{Op: "CreateFile", Path: joined, Err: errors.New("The filename syntax is incorrect.")}
	got = missingSendSource(refused, []string{joined})
	if !errors.Is(got, errUsage) || !strings.Contains(got.Error(), joined+" could not be opened: The filename syntax is incorrect. Put spaces, not commas,") {
		t.Fatalf("refused name error = %v", got)
	}
	internal := &os.PathError{Op: "open", Path: "/state/inbox.json", Err: os.ErrNotExist}
	if got := missingSendSource(internal, []string{missing}); got != error(internal) {
		t.Fatalf("a path the user did not give was rewritten: %v", got)
	}
}

func TestSendTakesAFolderAndRefusesALinkNamingThePathAndWhatToDo(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "tree")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "real.txt")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	batch, err := filetransfer.Prepare([]string{folder, target}, automaticTransferLimits)
	if err != nil || batch.Sources[0].Folder == nil || batch.Sources[1].Folder != nil {
		t.Fatalf("a folder and a file are both sent: %+v, %v", batch, err)
	}
	batch.Close()
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("no symbolic links here: ", err)
	}
	followed, err := filetransfer.Prepare([]string{link}, automaticTransferLimits)
	if err != nil || followed.Sources[0].Basename != "link.txt" || followed.Sources[0].Size != 1 {
		t.Fatalf("a link argument sends its target: %+v, %v", followed, err)
	}
	followed.Close()
	// The console's sends of an Inbox item (--inside) refuse the link.
	command := sendCommand()
	for flag, value := range map[string]string{"inside": dir, "unlimited": "true"} {
		if err := command.Flags().Set(flag, value); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := prepareSendPaths(context.Background(), command, nil, []string{"link.txt"}, "linux"); !errors.Is(err, errUsage) || !strings.Contains(err.Error(), link+" is not there or is a link") {
		t.Fatalf("a link with --inside = %v", err)
	}
	for _, paths := range [][]string{{target}, {"real.txt", "tree"}} {
		if _, err := prepareSendPaths(context.Background(), command, nil, paths, "linux"); !errors.Is(err, errUsage) {
			t.Fatalf("--inside with %q = %v", paths, err)
		}
	}
}
