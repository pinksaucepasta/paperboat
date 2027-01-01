package containers

import (
	"archive/tar"
	"archive/zip"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// The console and admin images carry the source maps of their scripts in mapsInImage, which no page serves. pbh gives them to the
// tracker it runs, so that errors there show the real file and line. A map finds its script by the debug id both carry.
const (
	mapsInImage = "/app/sourcemaps"
	// What GlitchTip takes in one upload.
	mapsBytes = 512 << 20
	mapsFiles = 10000
	// mapsAgain is when they are looked at again: after a success, and after a failure.
	mapsAgain, mapsRetry = 24 * time.Hour, 10 * time.Minute
)

//go:embed tracker_maps.py
var trackerMapsScript string

var (
	commitPattern  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	debugIDPattern = regexp.MustCompile(`(?m)^//# debugId=([0-9a-fA-F-]{36})\s*$`)
)

// giveTrackerMaps gives the running tracker the maps of the page images it has not got yet; maps of other versions leave it.
func giveTrackerMaps(ctx context.Context, name, owner string, images []string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	versions := map[string][]string{} // commit -> images: both pages usually come from one
	for _, image := range images {
		if err := EnsureImage(ctx, image, nil); err != nil {
			return err
		}
		label, err := docker(ctx, "image", "inspect", "--format", `{{index .Config.Labels "org.opencontainers.image.revision"}}`, image)
		commit := strings.TrimSpace(string(label))
		if err != nil || !commitPattern.MatchString(commit) {
			return errors.New("a page's image does not say its version")
		}
		versions[commit] = append(versions[commit], image)
	}
	current := []string{}
	for commit := range versions {
		current = append(current, commit)
	}
	slices.Sort(current)
	missing, err := trackerMaps(ctx, name, current, "", nil)
	for _, commit := range missing {
		if err != nil {
			break
		}
		_, err = trackerMaps(ctx, name, current, commit, func(to io.Writer) error {
			return packMaps(ctx, owner, commit, versions[commit], to)
		})
	}
	return err
}

// keepTrackerMaps gives them beside keepTracker, whose limits never wait for it.
func (s *serverRuntime) keepTrackerMaps(ctx context.Context, name string) {
	defer safego.Report()
	for said := ""; ctx.Err() == nil; {
		wait, problem := mapsAgain, ""
		if err := giveTrackerMaps(ctx, name, s.owner, s.c.TrackerPages); err != nil && ctx.Err() == nil {
			wait, problem = mapsRetry, err.Error()
		}
		if problem != "" && problem != said {
			fmt.Fprintf(s.out, "The error tracker shows errors of the console and the admin panel without readable code for now, pbh tries again: %s\n", problem)
		}
		said = problem
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

// trackerMaps runs tracker_maps.py, which says what is missing.
func trackerMaps(ctx context.Context, name string, current []string, add string, archive func(io.Writer) error) ([]string, error) {
	wanted, err := json.Marshal(map[string]any{"current": current, "add": add})
	if err != nil {
		return nil, err
	}
	said, err := trackerShell(ctx, name, trackerMapsScript, func(to io.Writer) error {
		if _, err := to.Write(append(wanted, '\n')); err != nil || archive == nil {
			return err
		}
		return archive(to)
	})
	if err != nil {
		return nil, fmt.Errorf("the source maps were not given to it: %w", err)
	}
	var answer struct {
		Missing []string
		Problem string
	}
	_, last, found := strings.Cut(said, "maps {")
	if !found || json.NewDecoder(strings.NewReader("{"+last)).Decode(&answer) != nil {
		return nil, errors.New("it did not say whether it took the source maps")
	}
	if answer.Problem != "" {
		return nil, errors.New("it refused the source maps: " + answer.Problem)
	}
	return answer.Missing, nil
}

// packMaps writes the upload of a version: the scripts and maps of its images and a manifest.
func packMaps(ctx context.Context, owner, commit string, images []string, to io.Writer) error {
	archive, manifest := zip.NewWriter(to), mapManifest{Org: "paperboat", Release: commit, Files: map[string]mapFile{}}
	name := serverContainer(owner, "maps") // never started: only a way to read the image
	for i, image := range images {
		if err := stopOwned(ctx, name, owner, serverStopSeconds); err != nil {
			return err
		}
		if _, err := docker(ctx, "create", "--name", name, "--label", ownerLabel+"="+owner, image); err != nil {
			return fmt.Errorf("open a page's image: %w", err)
		}
		cmd := exec.CommandContext(ctx, "docker", "cp", name+":"+mapsInImage, "-")
		cmd.WaitDelay = 2 * time.Second
		files, err := cmd.StdoutPipe()
		if err == nil {
			err = cmd.Start()
		}
		if err == nil {
			err = manifest.add(tar.NewReader(files), fmt.Sprintf("page%d", i+1), archive)
			files.Close() // after a failure nothing reads the rest
			if waited := cmd.Wait(); err == nil {
				err = waited
			}
		}
		if err = errors.Join(err, stopOwned(context.WithoutCancel(ctx), name, owner, serverStopSeconds)); err != nil {
			return fmt.Errorf("read the source maps of a page's image: %w", err)
		}
	}
	if len(manifest.Files) == 0 {
		return errors.New("the page images have no source maps")
	}
	list, err := archive.Create("manifest.json")
	if err != nil {
		return err
	}
	return errors.Join(json.NewEncoder(list).Encode(manifest), archive.Close())
}

// mapManifest is manifest.json of a Sentry artifact bundle.
type mapManifest struct {
	Org     string             `json:"org"`
	Release string             `json:"release"`
	Files   map[string]mapFile `json:"files"`
	count   int
	size    int64
}

type mapFile struct {
	URL     string            `json:"url"`
	Type    string            `json:"type"`
	Headers map[string]string `json:"headers"`
}

// add copies the scripts and maps of one page from files into archive below folder, and lists each script that has a map.
func (m *mapManifest) add(files *tar.Reader, folder string, archive *zip.Writer) error {
	ids, maps := map[string]string{}, map[string]bool{}
	for {
		header, err := files.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		_, name, below := strings.Cut(path.Clean(header.Name), "/") // without "sourcemaps/"
		script, isMap := strings.CutSuffix(name, ".map")
		if header.Typeflag != tar.TypeReg || !below || !strings.HasSuffix(script, ".js") {
			continue
		}
		m.count, m.size = m.count+1, m.size+header.Size
		if m.count >= mapsFiles || m.size > mapsBytes {
			return errors.New("they are more than the tracker takes")
		}
		entry, err := archive.Create(folder + "/" + name)
		if err != nil {
			return err
		}
		if isMap {
			maps[script] = true
			if _, err := io.Copy(entry, files); err != nil {
				return err
			}
			continue
		}
		text, err := io.ReadAll(files)
		if err != nil {
			return err
		}
		if found := debugIDPattern.FindAllSubmatch(text, -1); found != nil {
			ids[name] = string(found[len(found)-1][1])
		}
		if _, err := entry.Write(text); err != nil {
			return err
		}
	}
	for script, id := range ids {
		if !maps[script] {
			continue
		}
		url := "~/" + script
		if strings.HasPrefix(script, "static/") {
			url = "~/_next/" + script
		}
		m.Files[folder+"/"+script] = mapFile{url, "minified_source", map[string]string{"debug-id": id, "sourcemap": path.Base(script) + ".map"}}
		m.Files[folder+"/"+script+".map"] = mapFile{url + ".map", "source_map", map[string]string{"debug-id": id}}
	}
	return nil
}
