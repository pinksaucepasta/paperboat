package containers

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testDebugID = "0b6b2a5e-7c1f-4d8a-9a53-1f2e3d4c5b6a"

func TestMapManifest(t *testing.T) {
	var from, to bytes.Buffer
	files := tar.NewWriter(&from)
	for name, text := range map[string]string{
		"sourcemaps/static/chunks/a.js":      "a()\n//# debugId=" + testDebugID + "\n//# sourceMappingURL=a.js.map",
		"sourcemaps/static/chunks/a.js.map":  "{}",
		"sourcemaps/server/page.js":          "b()\n//# debugId=1b6b2a5e-7c1f-4d8a-9a53-1f2e3d4c5b6a\n",
		"sourcemaps/server/page.js.map":      "{}",
		"sourcemaps/server/no-map.js":        "c()\n//# debugId=2b6b2a5e-7c1f-4d8a-9a53-1f2e3d4c5b6a\n",
		"sourcemaps/server/no-id.js":         "d()",
		"sourcemaps/server/no-id.js.map":     "{}",
		"sourcemaps/static/media/letter.ttf": "font",
	} {
		if err := files.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(text))}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(files, text); err != nil {
			t.Fatal(err)
		}
	}
	files.Close()
	archive, manifest := zip.NewWriter(&to), mapManifest{Files: map[string]mapFile{}}
	if err := manifest.add(tar.NewReader(bytes.NewReader(from.Bytes())), "page1", archive); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Files) != 4 {
		t.Error(manifest.Files)
	}
	script, sourceMap := manifest.Files["page1/static/chunks/a.js"], manifest.Files["page1/static/chunks/a.js.map"]
	if script.URL != "~/_next/static/chunks/a.js" || script.Type != "minified_source" || script.Headers["debug-id"] != testDebugID || script.Headers["sourcemap"] != "a.js.map" ||
		sourceMap.Type != "source_map" || sourceMap.Headers["debug-id"] != testDebugID || manifest.Files["page1/server/page.js"].URL != "~/server/page.js" {
		t.Error(manifest.Files)
	}
	packed, err := zip.NewReader(bytes.NewReader(to.Bytes()), int64(to.Len()))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, file := range packed.File {
		names[file.Name] = true
	}
	for name := range manifest.Files {
		if !names[name] {
			t.Error("listed but not packed:", name)
		}
	}
	manifest.count = mapsFiles
	if err := manifest.add(tar.NewReader(&from), "page2", zip.NewWriter(io.Discard)); err == nil {
		t.Error("more files than the tracker takes were packed")
	}
}

// trackerReadsMaps is the part of TestTrackerIntegration about source maps: an error of a page shows the real file and line, and an
// update takes the old version's maps away.
func trackerReadsMaps(t *testing.T, dir string, keys TrackerKeys) {
	name, owner := TrackerContainer(dir), installationOwner(dir)
	image := func(commit, id string) string {
		folder := t.TempDir()
		for file, text := range map[string]string{
			"sourcemaps/static/a.js":     "function f(){throw new Error(\"x\")}\n//# debugId=" + id + "\n//# sourceMappingURL=a.js.map",
			"sourcemaps/static/a.js.map": `{"version":3,"file":"a.js","sources":["src/pay.ts"],"sourcesContent":["one\ntwo\nthree\nfour\n  throw new Error(\"x\")\n"],"names":[],"mappings":"AAAA,aAIE","debug_id":"` + id + `","debugId":"` + id + `"}`,
			"Dockerfile":                 "FROM scratch\nCOPY sourcemaps /app/sourcemaps\nLABEL org.opencontainers.image.revision=" + commit + "\nCMD [\"never-run\"]\n",
		} {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(folder, file)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(folder, file), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		tag := "pbh-test-maps:" + commit[:8]
		build, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		if _, err := dockerWithDeadline(build, "build", "-q", "-t", tag, folder); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = docker(context.Background(), "rmi", "-f", tag) })
		return tag
	}
	first, second := strings.Repeat("a", 40), strings.Repeat("b", 40)
	page := image(first, testDebugID)
	for range 2 { // the second time there is nothing to do
		if err := giveTrackerMaps(t.Context(), name, owner, []string{page, page}); err != nil {
			t.Fatal(err)
		}
	}
	if missing, err := trackerMaps(t.Context(), name, []string{first}, "", nil); err != nil || len(missing) != 0 {
		t.Fatal("the maps are not there", missing, err)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	ask := func(method, path, body, header, value string) string {
		request, err := http.NewRequestWithContext(t.Context(), method, "http://"+TrackerAddress+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set(header, value)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		text, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatal(method, path, response.StatusCode, err)
		}
		return string(text)
	}
	const script = "https://app.example.test/_next/static/a.js"
	readable := func() bool {
		return strings.Contains(ask(http.MethodGet, "/api/0/organizations/paperboat/issues/", "", "Authorization", "Bearer "+keys.Token), "src/pay.ts")
	}
	for try := 0; !readable(); try++ { // the first error of a script may come before its map is read
		if try == 30 {
			t.Fatal("the error does not show the real file")
		}
		ask(http.MethodPost, "/api/2/store/", fmt.Sprintf(`{"event_id":"%032x","level":"error","platform":"javascript","release":%q,
 "exception":{"values":[{"type":"Error","value":"maps","stacktrace":{"frames":[{"filename":%q,"abs_path":%q,"function":"f","lineno":1,"colno":14,"in_app":true}]}}]},
 "debug_meta":{"images":[{"type":"sourcemap","code_file":%q,"debug_id":%q}]}}`, 0xa000+try, first, script, script, script, testDebugID),
			"X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+keys.Projects["console"])
		time.Sleep(2 * time.Second)
	}
	if err := giveTrackerMaps(t.Context(), name, owner, []string{image(second, "3b6b2a5e-7c1f-4d8a-9a53-1f2e3d4c5b6a")}); err != nil {
		t.Fatal(err)
	}
	if missing, err := trackerMaps(t.Context(), name, []string{first, second}, "", nil); err != nil || strings.Join(missing, ",") != first {
		t.Fatal("not only the new version's maps are left", missing, err)
	}
}
