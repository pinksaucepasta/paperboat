// Package installsource identifies bytes explicitly supplied for installation.
// An official build marker is distribution policy, not proof of TUF verification.
package installsource

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/binarytarget"
)

const MaxBytes int64 = 256 << 20

const (
	Custom   = "custom"
	Official = "official"
)

var ErrInvalid = errors.New("supplied executable identity is invalid or its bytes changed")

type sourceIOError struct{ cause error }

func (e sourceIOError) Error() string   { return ErrInvalid.Error() }
func (e sourceIOError) Unwrap() []error { return []error{ErrInvalid, e.cause} }

func sourceIOFailure(err error) error {
	if err == nil {
		return nil
	}
	return sourceIOError{cause: err}
}

// Source travels with the existing protected installation declaration. Hashes
// bind the administrator-approved source to staged bytes; they do not establish
// publisher authenticity. Download verification happens before invoking install.
type Source struct {
	Version          string `json:"version"`
	Platform         string `json:"platform"`
	Architecture     string `json:"architecture"`
	SHA256           string `json:"sha256"`
	Length           int64  `json:"length"`
	Distribution     string `json:"distribution"`
	AutomaticUpdates bool   `json:"automatic_updates"`
}

func Current() (string, Source, error) {
	path, err := os.Executable()
	if err != nil {
		return "", Source{}, sourceIOFailure(err)
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return "", Source{}, sourceIOFailure(err)
	}
	source, err := Inspect(path, buildinfo.Version, buildinfo.Distribution)
	return path, source, err
}

// AutomaticUpdates is the automatic-update setting of a machine whose owner never chose one (no
// root/update/settings.json): on for an official release build, off for a custom build (a supplied file or a dev
// build), which has no release channel the owner opted into (PLAN F14-06).
func AutomaticUpdates(distribution string) bool { return distribution == Official }

func Inspect(path, version, distribution string) (Source, error) {
	if distribution != Official {
		distribution = Custom
	}
	s := Source{Version: version, Platform: runtime.GOOS, Architecture: runtime.GOARCH, Distribution: distribution, AutomaticUpdates: AutomaticUpdates(distribution)}
	length, digest, err := digestFile(path)
	if err != nil {
		return Source{}, err
	}
	s.Length, s.SHA256 = length, digest
	if err = s.Validate(); err != nil {
		return Source{}, err
	}
	if err = binarytarget.Validate(path, s.Platform, s.Architecture); err != nil {
		return Source{}, err
	}
	return s, nil
}

func (s Source) Validate() error {
	digest, err := hex.DecodeString(s.SHA256)
	if err != nil || len(digest) != sha256.Size || s.SHA256 != strings.ToLower(s.SHA256) || s.Length < 1 || s.Length > MaxBytes || strings.TrimSpace(s.Version) != s.Version || s.Version == "" || len(s.Version) > 128 || strings.ContainsAny(s.Version, "\x00\r\n\t ") || (s.Platform != "linux" && s.Platform != "darwin" && s.Platform != "windows") || (s.Architecture != "amd64" && s.Architecture != "arm64") || (s.Distribution != Custom && s.Distribution != Official) || (s.Distribution == Custom && s.AutomaticUpdates) {
		return ErrInvalid
	}
	return nil
}

// SameArtifact identifies verified executable bytes independently of installation
// update policy. A running native owner's original declaration keeps its policy;
// the current protected installation record controls automatic updates.
func (s Source) SameArtifact(other Source) bool {
	return s.Validate() == nil && other.Validate() == nil && s.Version == other.Version && s.Platform == other.Platform && s.Architecture == other.Architecture && s.SHA256 == other.SHA256 && s.Length == other.Length
}

func (s Source) Verify(path string) error {
	if err := s.Validate(); err != nil {
		return err
	}
	if err := VerifyDigest(path, s.Length, s.SHA256); err != nil {
		return err
	}
	return binarytarget.Validate(path, s.Platform, s.Architecture)
}

// VerifyDigest checks that path holds exactly length bytes with the given SHA-256 (see Digest).
func VerifyDigest(path string, length int64, sha256 string) error {
	got, sum, err := Digest(path)
	if err != nil {
		return err
	}
	if got != length || sum != sha256 {
		return ErrInvalid
	}
	return nil
}

// Digest returns the length and SHA-256 of the executable at path, hashing the file only when its on-disk identity
// changed since the last time. The Windows service definitions are rendered and verified from it on every 5 s
// reconciliation pass, which otherwise re-read ~100 MB per call (PR-03: 75 MB/s on an idle machine).
func Digest(path string) (int64, string, error) {
	identity, cacheable := fileIdentityOf(path)
	if cacheable {
		if length, sum, ok := verifiedFiles.lookup(path, identity); ok {
			return length, sum, nil
		}
	}
	hashedAt := time.Now()
	length, sum, err := digestFile(path)
	if err != nil {
		return 0, "", err
	}
	if after, ok := fileIdentityOf(path); cacheable && ok && after == identity {
		verifiedFiles.remember(path, identity, hashedAt, length, sum)
	}
	return length, sum, nil
}

// verifiedFiles remembers files whose bytes matched a source, keyed by their exact on-disk
// identity (device, inode, size, mtime and ctime), so the updater's 5 s reconciliation does not
// re-hash two ~100 MB executables on every pass (~13% of a core and ~1,000 wakeups/s idle).
// Any write, replacement, chmod or chown changes the identity and forces a full hash; forging
// ctime takes root, which already controls these root-owned files.
var verifiedFiles = &verificationCache{entries: map[string]verifiedFile{}}

const maxVerifiedFiles = 16

// racyWindow covers file-time granularity (Windows timestamps advance per ~16 ms tick, Linux ctime per jiffy): a
// same-size rewrite within one tick keeps the identity, so an entry is served only once the file's last change is
// this much older than its hash. Prior art: git's racy-clean index entries (Documentation/technical/racy-git.txt).
const racyWindow = time.Second

type verifiedFile struct {
	identity fileIdentity
	hashedAt time.Time
	length   int64
	sha256   string
}

type verificationCache struct {
	mu      sync.Mutex
	entries map[string]verifiedFile
}

func (c *verificationCache) lookup(path string, identity fileIdentity) (int64, string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[path]
	if !ok || entry.identity != identity || !entry.identity.changed().Before(entry.hashedAt.Add(-racyWindow)) {
		return 0, "", false
	}
	return entry.length, entry.sha256, true
}

func (c *verificationCache) remember(path string, identity fileIdentity, hashedAt time.Time, length int64, sha256 string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[path]; !ok && len(c.entries) >= maxVerifiedFiles {
		clear(c.entries)
	}
	c.entries[path] = verifiedFile{identity, hashedAt, length, sha256}
}

func digestFile(path string) (length int64, digest string, resultErr error) {
	defer diagnostics.UpdateStep("artifact_hash")()
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return 0, "", ErrInvalid
	}
	before, err := os.Lstat(path)
	if err != nil {
		return 0, "", sourceIOFailure(err)
	}
	if !before.Mode().IsRegular() || before.Mode()&os.ModeSymlink != 0 || before.Size() < 1 || before.Size() > MaxBytes {
		return 0, "", ErrInvalid
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, "", sourceIOFailure(err)
	}
	defer closeDigestFile(f, &length, &digest, &resultErr)()
	opened, err := f.Stat()
	if err != nil {
		return 0, "", sourceIOFailure(err)
	}
	if !os.SameFile(before, opened) {
		return 0, "", ErrInvalid
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, MaxBytes+1))
	if err != nil {
		return 0, "", sourceIOFailure(err)
	}
	if n != before.Size() {
		return 0, "", ErrInvalid
	}
	after, err := f.Stat()
	if err != nil {
		return 0, "", sourceIOFailure(err)
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return 0, "", ErrInvalid
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

// closeDigestFile owns the descriptor acquired for hashing. Failed cleanup must
// not leave an apparently usable source identity, even when hashing succeeded.
func closeDigestFile(file *os.File, length *int64, digest *string, resultErr *error) func() {
	return func() {
		if closeErr := file.Close(); closeErr != nil {
			*resultErr = sourceIOFailure(errors.Join(*resultErr, closeErr))
			*length = 0
			*digest = ""
		}
	}
}
