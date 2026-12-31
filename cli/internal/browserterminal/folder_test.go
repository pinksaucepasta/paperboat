//go:build !js

package browserterminal

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
)

// The bytes the page joins are the ones pb send streams for the same folder, whatever order the browser lists it in.
func TestPackedFolderIsWhatPbSendSends(t *testing.T) {
	for _, platform := range []string{"linux", "windows"} {
		root := filepath.Join(t.TempDir(), "photos")
		long := strings.Repeat("long-", 25) + "ünï.txt"
		files := map[string]string{"a-b.txt": "1", "a/b.txt": strings.Repeat("x", 700), "a/" + long: "", ".hidden": "h", "CON.txt": "c"}
		if err := os.MkdirAll(filepath.Join(root, "empty"), 0o755); err != nil {
			t.Fatal(err)
		}
		for name, body := range files {
			path := filepath.Join(root, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		batch, err := filetransfer.Prepare([]string{root}, filetransfer.Limits{Rename: func(name string) string { return transfername.Receivable(platform, name) }})
		if err != nil {
			t.Fatal(err)
		}
		defer batch.Close()
		want, err := io.ReadAll(batch.Sources[0].Reader)
		if err != nil {
			t.Fatal(err)
		}

		asked := folderPacking{Platform: platform, Name: "photos"}
		if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || path == root {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			size := int64(-1)
			if !d.IsDir() {
				size = int64(len(files[filepath.ToSlash(rel)]))
			}
			asked.Paths, asked.Sizes = append(asked.Paths, filepath.ToSlash(rel)), append(asked.Sizes, size)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		slices.Reverse(asked.Paths)
		slices.Reverse(asked.Sizes)
		request, _ := json.Marshal(asked)
		answer, headers, err := packFolder(request, func() {})
		if err != nil {
			t.Fatal(err)
		}
		var packed packedFolder
		if err := json.Unmarshal(answer, &packed); err != nil {
			t.Fatal(err)
		}
		var got bytes.Buffer
		for i, at := range packed.Order {
			got.Write(headers[:packed.Headers[i]])
			headers = headers[packed.Headers[i]:]
			body := files[asked.Paths[at]]
			got.WriteString(body)
			got.Write(make([]byte, (512-len(body)%512)%512))
		}
		got.Write(make([]byte, 1024))
		if !bytes.Equal(got.Bytes(), want) {
			t.Fatalf("%s: the packed folder (%d bytes) is not pb send's (%d bytes)", platform, got.Len(), len(want))
		}
		if packed.Renamed != (platform == "windows") {
			t.Fatalf("%s: renamed = %t", platform, packed.Renamed)
		}
	}
}

func TestFolderTheMachineCannotStoreIsRefusedWithItsPath(t *testing.T) {
	_, _, err := packFolder([]byte(`{"platform":"darwin","name":"docs","paths":["a.txt","A.txt"],"sizes":[1,1]}`), func() {})
	if err == nil || !strings.Contains(err.Error(), "a.txt") || !strings.Contains(err.Error(), "Nothing was sent") {
		t.Fatalf("two names that are one on macOS: %v", err)
	}
	if _, _, err := packFolder([]byte(`{"platform":"linux","name":"docs","paths":["a.txt","A.txt"],"sizes":[1,1]}`), func() {}); err != nil {
		t.Fatalf("Linux keeps both: %v", err)
	}
}
