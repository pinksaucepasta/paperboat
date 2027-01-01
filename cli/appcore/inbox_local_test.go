//go:build linux

package appcore

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestInboxListsOpensAndDeletesReceivedFolders(t *testing.T) {
	c, _ := sendCore(t)
	root := c.inboxDir()
	outside := t.TempDir()
	write := func(base, rel string) {
		path := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const unfinished = ".paperboat-unpack-transfer_0f8e2c1a-9b3d-4e5f-a617-28394a5b6c7d"
	// A name of Paperboat's own is its own in the top folder only: inside a received folder it was received.
	for _, rel := range []string{"note.txt", ".env", "proj/b.txt", "proj/sub/deep.txt", "proj/.env", "proj/.paperboat-receipts.json",
		".paperboat-receipts.json", ".paperboat-saved.json", unfinished + "/a"} {
		write(root, rel)
	}
	write(outside, "secret")
	for _, link := range []string{"away", "proj/away"} {
		if err := os.Symlink(outside, filepath.Join(root, filepath.FromSlash(link))); err != nil {
			t.Fatal(err)
		}
	}
	rows := func(method, args string) map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, row := range call(t, c, method, args)["files"].([]any) {
			file := row.(map[string]any)
			out[file["id"].(string)] = file
		}
		return out
	}

	top := rows("inbox.list", "{}")
	if len(top) != 3 || top["note.txt"] == nil || top[".env"] == nil || top["proj"]["isFolder"] != true || top["proj"]["items"] != float64(4) {
		t.Fatalf("inbox.list = %v; want the two files and the folder with its four items", top)
	}
	var ids []any
	for _, row := range call(t, c, "inbox.folder", `{"id":"proj"}`)["files"].([]any) {
		ids = append(ids, row.(map[string]any)["id"])
	}
	if want := []any{"proj/sub", "proj/.env", "proj/.paperboat-receipts.json", "proj/b.txt"}; !slices.Equal(ids, want) {
		t.Fatalf("inbox.folder = %v; want the folder first, then the files: %v", ids, want)
	}
	if nested := rows("inbox.folder", `{"id":"proj/sub"}`); nested["proj/sub/deep.txt"] == nil {
		t.Fatalf("inbox.folder proj/sub = %v", nested)
	}
	for _, id := range []string{"", ".", "..", "away", "proj/away", "proj/.env", "note.txt", "gone", "proj/../..", unfinished} {
		if code := callCode(c, "inbox.folder", `{"id":"`+id+`"}`); code != "not_found" {
			t.Errorf("inbox.folder %q = %q", id, code)
		}
	}
	for _, id := range []string{"", ".", "..", "../x", "away", "away/secret", "proj/away/secret", ".paperboat-receipts.json", ".paperboat-saved.json", unfinished, unfinished + "/a", "/etc/passwd"} {
		if code := callCode(c, "inbox.delete", `{"id":"`+id+`"}`); code != "not_found" {
			t.Errorf("inbox.delete %q = %q", id, code)
		}
	}

	for _, id := range []string{".env", "proj/.env", "proj/sub/deep.txt", "proj/sub", "proj"} {
		if code := callCode(c, "inbox.delete", `{"id":"`+id+`"}`); code != "" {
			t.Fatalf("inbox.delete %q = %q", id, code)
		}
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(id))); !os.IsNotExist(err) {
			t.Fatalf("%s is still there: %v", id, err)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "secret")); err != nil {
		t.Fatalf("deleting a folder removed what its link pointed to: %v", err)
	}
}
