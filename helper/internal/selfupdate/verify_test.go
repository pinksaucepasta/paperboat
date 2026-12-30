package selfupdate

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"github.com/sigstore/sigstore/pkg/signature"
	"github.com/theupdateframework/go-tuf/v2/metadata"
)

// signedRepository serves TUF metadata (consistent snapshot, one key per role) naming files as targets.
func signedRepository(t *testing.T, files map[string][]byte) (root []byte, server *httptest.Server) {
	t.Helper()
	keys := map[string]ed25519.PrivateKey{}
	rootMeta := metadata.Root(time.Now().UTC().Add(24 * time.Hour))
	rootMeta.Signed.ConsistentSnapshot = true
	for _, role := range []string{"root", "targets", "snapshot", "timestamp"} {
		_, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		keys[role] = private
		key, err := metadata.KeyFromPublicKey(private.Public())
		if err != nil {
			t.Fatal(err)
		}
		if err := rootMeta.Signed.AddKey(key, role); err != nil {
			t.Fatal(err)
		}
	}
	targets := metadata.Targets(time.Now().UTC().Add(24 * time.Hour))
	for name, body := range files {
		info, err := metadata.TargetFile().FromBytes(name, body, "sha256")
		if err != nil {
			t.Fatal(err)
		}
		custom := json.RawMessage(`{"repository":"example/paperboat","url":"https://github.com/example/paperboat/releases/download/selfhost-` + filepath.Base(filepath.Dir(name)) + `/` + filepath.Base(name) + `"}`)
		if strings.HasPrefix(filepath.Base(name), "pb-") {
			custom = body // pb's target: what the test wants its index to say
		}
		info.Custom = &custom
		targets.Signed.Targets[name] = info
	}
	snapshot := metadata.Snapshot(time.Now().UTC().Add(24 * time.Hour))
	snapshot.Signed.Meta["targets.json"] = metadata.MetaFile(1)
	timestamp := metadata.Timestamp(time.Now().UTC().Add(time.Hour))
	timestamp.Signed.Meta["snapshot.json"] = metadata.MetaFile(1)
	for role, value := range map[string]interface {
		Sign(signature.Signer) (*metadata.Signature, error)
	}{"root": rootMeta, "targets": targets, "snapshot": snapshot, "timestamp": timestamp} {
		signer, err := signature.LoadSigner(keys[role], crypto.Hash(0))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := value.Sign(signer); err != nil {
			t.Fatal(err)
		}
	}
	served := map[string][]byte{}
	for name, value := range map[string]interface{ ToBytes(bool) ([]byte, error) }{"/metadata/timestamp.json": timestamp, "/metadata/1.snapshot.json": snapshot, "/metadata/1.targets.json": targets} {
		body, err := value.ToBytes(false)
		if err != nil {
			t.Fatal(err)
		}
		served[name] = body
	}
	root, err := rootMeta.ToBytes(false)
	if err != nil {
		t.Fatal(err)
	}
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, ok := served[r.URL.Path]; ok {
			_, _ = w.Write(body)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	return root, server
}

// A bundle verifies only when the signed metadata names it with its exact length and sha256; a tampered bundle,
// a version that is not a signed target, and metadata signed by another root are refused before anything changes.
func TestVerifyAcceptsOnlyTheSignedBundle(t *testing.T) {
	bundle := []byte("self-host bundle 2026.11.19.1")
	root, server := signedRepository(t, map[string][]byte{TargetName("2026.11.19.1", "amd64"): bundle})
	dir := t.TempDir()
	path := filepath.Join(dir, "bundle.tar.gz")
	if err := os.WriteFile(path, bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	verify := func(root []byte, version, file string) error {
		return Verify(context.Background(), server.URL, root, t.TempDir(), version, "amd64", "stable", file, server.Client())
	}
	if err := verify(root, "2026.11.19.1", path); err != nil {
		t.Fatalf("signed bundle refused: %v", err)
	}
	if signed, err := Target(context.Background(), server.URL, root, t.TempDir(), "2026.11.19.1", "amd64", "stable", server.Client()); err != nil || signed.URL != "https://github.com/example/paperboat/releases/download/selfhost-2026.11.19.1/paperboat-selfhost-linux-amd64.tar.gz" {
		t.Fatalf("signed bundle = %+v, %v", signed, err)
	}
	tampered := filepath.Join(dir, "tampered.tar.gz")
	if err := os.WriteFile(tampered, append([]byte("x"), bundle[1:]...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verify(root, "2026.11.19.1", tampered); !errors.Is(err, ErrSignature) {
		t.Fatalf("tampered bundle: %v", err)
	}
	if err := verify(root, "2026.11.19.2", path); !errors.Is(err, ErrSignature) {
		t.Fatalf("unsigned version: %v", err)
	}
	otherRoot, _ := signedRepository(t, nil)
	if err := verify(otherRoot, "2026.11.19.1", path); !errors.Is(err, ErrSignature) {
		t.Fatalf("metadata under another root: %v", err)
	}
	// A network failure is its own refusal, and still a refusal.
	server.Close()
	if err := verify(root, "2026.11.19.1", path); !errors.Is(err, ErrFetch) || errors.Is(err, ErrSignature) {
		t.Fatalf("unreachable metadata: %v", err)
	}
}

func TestLatestIsTheNewestSignedVersionForThisArchitecture(t *testing.T) {
	root, server := signedRepository(t, map[string][]byte{
		TargetName("2026.11.19.2", "amd64"):  []byte("a"),
		TargetName("2026.11.19.10", "amd64"): []byte("b"),
		TargetName("2026.12.01.1", "arm64"):  []byte("c"),
	})
	got, err := Latest(context.Background(), server.URL, root, t.TempDir(), "amd64", "stable", server.Client())
	if err != nil || got != "2026.11.19.10" {
		t.Fatalf("Latest = %q, %v", got, err)
	}
	if _, err := Latest(context.Background(), server.URL, root, t.TempDir(), "riscv64", "stable", server.Client()); !errors.Is(err, ErrSignature) {
		t.Fatalf("no bundle for the architecture: %v", err)
	}
	if !Newer("2026.11.19.10", "2026.11.19.9") || Newer("2026.11.19.1", "2026.11.19.1") || Newer("development", "2026.11.19.1") {
		t.Fatal("Newer compares release versions numerically")
	}
}

// The next channel's bundle (next/selfhost/…) is seen and installed only by a machine whose settings name the next
// channel; every other machine keeps the stable bundle.
func TestNextBundleOnlyInTheNextChannel(t *testing.T) {
	root, server := signedRepository(t, map[string][]byte{
		TargetName("2026.11.19.1", "amd64"):           []byte("stable"),
		"next/" + TargetName("2026.11.20.1", "amd64"): []byte("next"),
	})
	for channel, want := range map[string]string{"stable": "2026.11.19.1", "next": "2026.11.20.1"} {
		got, err := Latest(context.Background(), server.URL, root, t.TempDir(), "amd64", channel, server.Client())
		if err != nil || got != want {
			t.Fatalf("channel %q: Latest = %q, %v", channel, got, err)
		}
		signed, err := Target(context.Background(), server.URL, root, t.TempDir(), "2026.11.20.1", "amd64", channel, server.Client())
		if channel == "next" && (err != nil || signed.URL != "https://github.com/example/paperboat/releases/download/selfhost-2026.11.20.1/paperboat-selfhost-linux-amd64.tar.gz") {
			t.Fatalf("channel next: Target = %+v, %v", signed, err)
		}
		if channel != "next" && !errors.Is(err, ErrSignature) {
			t.Fatalf("channel %q installed the next bundle: %v", channel, err)
		}
	}
}

type githubStub struct {
	metadata http.RoundTripper
	assets   map[string][]byte
}

func (g githubStub) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != releaseindex.DownloadHost {
		return g.metadata.RoundTrip(r)
	}
	answer := httptest.NewRecorder()
	if body, ok := g.assets[r.URL.String()]; ok {
		_, _ = answer.Write(body)
	} else {
		answer.WriteHeader(http.StatusNotFound)
	}
	return answer.Result(), nil
}

// A version that is no longer the newest installs from its own signed file: a restored backup or a node behind its server.
func TestAnOlderStableVersionInstallsFromItsSignedFile(t *testing.T) {
	const old, repository = "2026.11.01.1", "example/paperboat"
	bundle := []byte("self-host bundle " + old)
	sum := sha256.Sum256(bundle)
	name := releaseindex.SelfhostAsset("amd64")
	file, err := json.Marshal(releaseindex.Version{Version: old, DataFormat: releaseindex.DataFormat, Assets: map[string]releaseindex.VersionAsset{
		name: {URL: releaseindex.DownloadURL(repository, "selfhost-"+old, name), SHA256: hex.EncodeToString(sum[:]), Length: int64(len(bundle))}}})
	if err != nil {
		t.Fatal(err)
	}
	root, server := signedRepository(t, map[string][]byte{TargetName("2026.11.19.1", "amd64"): []byte("newest"), releaseindex.VersionTargetPath(old): file})
	path := filepath.Join(t.TempDir(), "bundle.tar.gz")
	if err := os.WriteFile(path, bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	client := func(served []byte) *http.Client {
		return &http.Client{Transport: githubStub{server.Client().Transport, map[string][]byte{releaseindex.VersionFileURL(repository, old): served}}}
	}
	if err := Verify(context.Background(), server.URL, root, t.TempDir(), old, "amd64", "stable", path, client(file)); err != nil {
		t.Fatalf("an older signed version: %v", err)
	}
	if err := Verify(context.Background(), server.URL, root, t.TempDir(), old, "amd64", "stable", path, client(append([]byte(" "), file[1:]...))); err == nil {
		t.Fatal("a changed version file was used")
	}
	if _, err := Target(context.Background(), server.URL, root, t.TempDir(), old, "arm64", "stable", client(file)); !errors.Is(err, ErrSignature) {
		t.Fatalf("an architecture the version does not have: %v", err)
	}
	if latest, err := Latest(context.Background(), server.URL, root, t.TempDir(), "amd64", "stable", client(file)); err != nil || latest != "2026.11.19.1" {
		t.Fatalf("Latest = %q %v", latest, err)
	}
}

// pb's targets carry the list of withdrawn versions; pbh, the same release, follows it.
func TestAWithdrawnVersionIsNotInstalled(t *testing.T) {
	const good, bad = "2026.11.18.1", "2026.11.19.1"
	files := func(index string) map[string][]byte {
		return map[string][]byte{TargetName(bad, "amd64"): []byte("bundle"), releaseindex.VersionTargetPath(good): []byte("{}"), releaseindex.VersionTargetPath(bad): []byte("{}"),
			"pb-linux-amd64": []byte(`{"release_index":` + index + `}`)}
	}
	for name, c := range map[string]struct {
		index     string
		withdrawn bool
	}{
		"nothing withdrawn":  {`{"version":"` + bad + `"}`, false},
		"listed":             {`{"version":"2026.11.20.1","revoked_versions":["` + bad + `"]}`, true},
		"quarantined":        {`{"version":"` + bad + `","deployment_plan":{"rollout_state":"quarantined"}}`, true},
		"another one listed": {`{"version":"2026.11.20.1","revoked_versions":["2026.11.17.1"]}`, false},
	} {
		root, server := signedRepository(t, files(c.index))
		want, latest := error(nil), bad
		if c.withdrawn {
			want, latest = ErrWithdrawn, good
		}
		if err := Permitted(t.Context(), server.URL, root, t.TempDir(), bad, "amd64", server.Client()); !errors.Is(err, want) {
			t.Errorf("%s: Permitted: %v", name, err)
		}
		if _, err := Target(t.Context(), server.URL, root, t.TempDir(), bad, "amd64", "stable", server.Client()); !errors.Is(err, want) {
			t.Errorf("%s: Target: %v", name, err)
		}
		if got, err := Latest(t.Context(), server.URL, root, t.TempDir(), "amd64", "stable", server.Client()); err != nil || got != latest {
			t.Errorf("%s: Latest = %q %v", name, got, err)
		}
	}
	root, server := signedRepository(t, files(`"x"`))
	if _, err := Target(t.Context(), server.URL, root, t.TempDir(), bad, "amd64", "stable", server.Client()); !errors.Is(err, ErrSignature) {
		t.Errorf("an unreadable list: %v", err)
	}
}
