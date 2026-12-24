package e2e

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
)

// P3 of the upgrade matrix: the real updater (`pb update`: the user daemon asks the updater service, which resolves the
// signed TUF channel, downloads the asset, verifies it and activates it). The channel is this run's own: the
// publisher (cli/tools/tuf-repository, e2etest build) mints a throwaway root, both builds embed it, the server serves
// the signed metadata from its release directory and a local HTTPS server stands in for GitHub's release assets.
// Only the e2etest build tag links that root and host; every signature, digest, length and expiry check is the
// release build's (shared/tufroot, shared/releaseindex). Prior art: tailscale clientupdate/distsign/distsign_test.go
// (newTestServer: freshly generated root keys sign a local package server, and the real client verifies against them).
//
// FROM and TO are official builds of HEAD (automatic updates are on only for official builds) at the two p3Versions; only TO is published,
// and it is the version the server names (startServer).

const p3Repository = "pinksaucepasta/paperboat"

func p3Versions() (from, to string) {
	return p3Day + ".1", p3Day + ".2"
}

// p3Day is read once: the server is started with TO before the builds are made, maybe across midnight.
var p3Day = time.Now().UTC().Format("2006.01.02")

// p3 holds the run's P3 channel: the builds' paths and what verifies a cell.
type p3Channel struct {
	from, to         string // versions
	fromPath, toPath string // in the work directory
	assets           *http.Server
}

// p3Setup builds the publisher, mints the root, builds FROM and TO with it, publishes TO and serves its asset.
func (e *e2eCore) p3Setup() error {
	port := freePort(e.t, "0.0.0.0") // the range the machines' firewall allows
	ln, err := net.Listen("tcp", "0.0.0.0:"+port)
	if err != nil {
		return err
	}
	assetHost := e.host + ":" + port
	from, to := p3Versions()
	work := filepath.Join(e.work, "p3")
	assets := filepath.Join(work, "assets")
	if err := os.MkdirAll(filepath.Join(assets, p3Repository, "releases", "download", to), 0o755); err != nil {
		return err
	}
	tool := filepath.Join(work, "paperboat-tuf")
	hostFlag := "-X github.com/pinksaucepasta/paperboat/shared/releaseindex.e2eDownloadHost=" + assetHost
	if err := e.goBuild(tool, "./tools/tuf-repository", hostFlag, runtime.GOARCH); err != nil {
		return err
	}
	keys := filepath.Join(work, "root")
	if err := runIn(time.Minute, work, append(os.Environ(), "PAPERBOAT_TUF_CI=1"), tool, "e2e-root", "-out", keys); err != nil {
		return err
	}
	root, err := os.ReadFile(filepath.Join(keys, "root.json"))
	if err != nil {
		return err
	}
	commit := os.Getenv("GITHUB_SHA")
	if commit == "" {
		if commit, err = e.run(time.Minute, "git", "rev-parse", "HEAD"); err != nil {
			return err
		}
	}
	commit = strings.TrimSpace(commit)
	p, url := "github.com/pinksaucepasta/paperboat/cli/internal/buildinfo", e.serverURL()
	link := func(version string) string {
		return fmt.Sprintf("%[5]s -X github.com/pinksaucepasta/paperboat/shared/tufroot.e2eRoot=%[4]s -X %[1]s.Distribution=official -X %[1]s.Version=%[2]s -X %[1]s.Commit=%[6]s -X %[1]s.ProtocolVersion=1 -X %[1]s.DefaultServerURL=%[3]s -X %[1]s.DefaultReleaseURL=%[3]s",
			p, version, url, base64.StdEncoding.EncodeToString(root), hostFlag, commit)
	}
	e.p3 = &p3Channel{from: from, to: to, fromPath: filepath.Join(work, "pb-p3-from"), toPath: filepath.Join(work, "pb-p3-to")}
	if err := e.goBuild(e.p3.fromPath, "./cmd/pb", link(from), runtime.GOARCH); err != nil {
		return err
	}
	if err := e.goBuild(e.p3.toPath, "./cmd/pb", link(to), runtime.GOARCH); err != nil {
		return err
	}
	if err := e.p3Publish(tool, keys, work, assets, to); err != nil {
		return err
	}
	e.p3.assets = &http.Server{Handler: http.FileServer(http.Dir(assets)), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		_ = e.p3.assets.ServeTLS(ln, filepath.Join(e.work, "tls.pem"), filepath.Join(e.work, "tls.key"))
	}()
	e.t.Cleanup(func() { _ = e.p3.assets.Close() })
	return nil
}

// p3Publish signs TO into the server's release directory (release/tuf) with the online key the root authorizes; the
// other platforms' assets are placeholders (the machines run the host's linux architecture), as the publisher's own tests publish them.
func (e *e2eCore) p3Publish(tool, keys, work, assets, version string) error {
	artifacts := filepath.Join(work, "artifacts")
	if err := os.MkdirAll(artifacts, 0o700); err != nil {
		return err
	}
	toBytes, err := os.ReadFile(e.p3.toPath)
	if err != nil {
		return err
	}
	for _, t := range [][2]string{{"linux", "amd64"}, {"linux", "arm64"}, {"darwin", "arm64"}, {"windows", "amd64"}, {"windows", "arm64"}} {
		name, body := releaseindex.AssetName(t[0], t[1]), []byte("e2e placeholder "+t[0]+"-"+t[1])
		if t == [2]string{"linux", runtime.GOARCH} {
			body = toBytes
			if err := os.WriteFile(filepath.Join(assets, p3Repository, "releases", "download", version, name), body, 0o644); err != nil {
				return err
			}
		}
		if err := os.WriteFile(filepath.Join(artifacts, name), body, 0o600); err != nil {
			return err
		}
	}
	evidence := map[string]string{}
	for _, arch := range []string{"amd64", "arm64"} {
		path := filepath.Join(work, "windows-"+arch+"-native-qualification.json")
		raw := `{"schema":"paperboat.windows-native-qualification/v1","release_version":"` + version + `","platform":"windows","architecture":"` + arch + `","status":"passed","native_tested":true,"windows_build":"26100","runner":"e2e"}`
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			return err
		}
		evidence[arch] = path
	}
	online, err := os.ReadFile(filepath.Join(keys, "online.key"))
	if err != nil {
		return err
	}
	manifest, plan, err := e.p3Plan(work, artifacts, version)
	if err != nil {
		return err
	}
	repository := filepath.Join(e.work, "release", "tuf")
	env := append(os.Environ(), "PAPERBOAT_TUF_CI=1", "PAPERBOAT_TUF_ONLINE_KEY="+string(online), "PAPERBOAT_GITHUB_REPOSITORY="+p3Repository,
		"PAPERBOAT_RELEASE_SOURCE_COMMIT="+p3SourceCommit)
	for _, args := range [][]string{
		{"init", "-repository", repository, "-trusted-root", filepath.Join(keys, "root.json")},
		{"publish", "-repository", repository, "-version", version, "-artifacts", artifacts, "-rollout-revision", "1",
			"-manifest", manifest, "-deployment-plan", plan,
			"-windows-amd64-native-evidence", evidence["amd64"], "-windows-arm64-native-evidence", evidence["arm64"]},
		{"verify-published", "-repository", repository},
	} {
		if err := runIn(2*time.Minute, work, env, tool, args...); err != nil {
			return err
		}
	}
	return nil
}

// p3StabilityWindow is the channel's signed stability window: the release default (10 min) shortened so a cell sees the
// activation helper finish and FROM retire; the rollback design is the release's.
const (
	p3StabilityWindow = time.Minute
	p3SourceCommit    = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
)

// p3Plan writes the release's manifest and deployment plan as release.yml does (tools/release-plan), every wave open
// at once (the dev acceptance edit) and the stability window shortened to p3StabilityWindow.
func (e *e2eCore) p3Plan(work, artifacts, version string) (manifest, plan string, err error) {
	tool := filepath.Join(work, "release-plan")
	if err := runIn(10*time.Minute, filepath.Join(e.root, "cli"), os.Environ(), "go", "build", "-o", tool, "./tools/release-plan"); err != nil {
		return "", "", err
	}
	toolchain, err := e.run(time.Minute, "go", "env", "GOVERSION")
	if err != nil {
		return "", "", err
	}
	manifest, plan = filepath.Join(work, "manifest.json"), filepath.Join(work, "deployment-plan.json")
	if err := runIn(time.Minute, work, os.Environ(), tool, "manifest", "-version", version, "-source-commit", p3SourceCommit,
		"-toolchain", strings.TrimSpace(toolchain), "-artifacts", artifacts, "-output", manifest); err != nil {
		return "", "", err
	}
	if err := runIn(time.Minute, work, os.Environ(), tool, "plan", "-manifest", manifest, "-policy-revision", "1", "-severity", "routine",
		"-cohort-seed", "e2e-"+version, "-output", plan); err != nil {
		return "", "", err
	}
	raw, err := os.ReadFile(plan)
	if err != nil {
		return "", "", err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", "", err
	}
	cohorts, ok := doc["cohorts"].([]any)
	activation, okActivation := doc["activation"].(map[string]any)
	if !ok || !okActivation {
		return "", "", fmt.Errorf("release plan %s has no cohorts or activation", plan)
	}
	for _, cohort := range cohorts {
		entry, ok := cohort.(map[string]any)
		if !ok {
			return "", "", fmt.Errorf("release plan %s has a malformed cohort", plan)
		}
		entry["percentage"] = 100
	}
	activation["stability_window_seconds"] = int(p3StabilityWindow / time.Second)
	if raw, err = json.Marshal(doc); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(plan, append(raw, '\n'), 0o600); err != nil {
		return "", "", err
	}
	return manifest, plan, runIn(time.Minute, work, os.Environ(), tool, "validate", "-manifest", manifest, "-plan", plan, "-artifacts", artifacts)
}

// goBuild builds a cli package with the e2etest tag (the P3 seam) for linux.
func (e *e2eCore) goBuild(out, pkg, ldflags, arch string) error {
	return runIn(10*time.Minute, filepath.Join(e.root, "cli"), append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch),
		"go", "build", "-tags", "e2etest", "-trimpath", "-ldflags", ldflags, "-o", out, pkg)
}

// runIn runs a command bounded, in dir with env; the error carries the output's tail.
func runIn(bound time.Duration, dir string, env []string, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env = dir, env
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w: %s", filepath.Base(name), args[0], err, lastBytes(string(out), 2000))
	}
	return nil
}
