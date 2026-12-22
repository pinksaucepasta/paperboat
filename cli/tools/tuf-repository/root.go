package main

import (
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"time"

	"github.com/sigstore/sigstore/pkg/signature"
	"github.com/theupdateframework/go-tuf/v2/metadata"
)

// newRoot (new-root -out DIR) makes the first root of a new release origin: DIR/root.json (the public root that goes to
// shared/tufroot/trusted-root.json), DIR/root.key (offline, never in CI) and DIR/online.key (PAPERBOAT_TUF_ONLINE_KEY).
// Installed clients trust the root they shipped with, so an existing origin rotates its root instead
// (server/docs/runbooks/release-metadata.md).
func newRoot(args []string) error {
	fs := flag.NewFlagSet("new-root", flag.ContinueOnError)
	out := fs.String("out", "", "absent output directory")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || !filepath.IsAbs(*out) {
		return errors.New("usage: paperboat-tuf new-root -out /absolute/new/dir")
	}
	rootKey, err := mintRoot(*out, 2*365*24*time.Hour)
	if err != nil {
		return err
	}
	return writeSeed(filepath.Join(*out, "root.key"), rootKey)
}

// mintRoot writes root.json and online.key to the new directory out: one root key and one online key for targets,
// snapshot and timestamp, threshold one. It returns the root key.
func mintRoot(out string, lifetime time.Duration) (ed25519.PrivateKey, error) {
	_, rootKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	_, online, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	root := metadata.Root(time.Now().UTC().Add(lifetime))
	root.Signed.ConsistentSnapshot = true
	for _, role := range []string{"root", "targets", "snapshot", "timestamp"} {
		private := online
		if role == "root" {
			private = rootKey
		}
		key, err := metadata.KeyFromPublicKey(private.Public())
		if err != nil {
			return nil, err
		}
		if err := root.Signed.AddKey(key, role); err != nil {
			return nil, err
		}
	}
	signer, err := signature.LoadSigner(rootKey, crypto.Hash(0))
	if err != nil {
		return nil, err
	}
	if _, err := root.Sign(signer); err != nil {
		return nil, err
	}
	if err := os.Mkdir(out, 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(out, "root.json"), mustMetadataBytes(root), 0o600); err != nil {
		return nil, err
	}
	return rootKey, writeSeed(filepath.Join(out, "online.key"), online)
}

// writeSeed writes a key in the form PAPERBOAT_TUF_ONLINE_KEY takes.
func writeSeed(path string, key ed25519.PrivateKey) error {
	return os.WriteFile(path, []byte(base64.RawStdEncoding.EncodeToString(key.Seed())), 0o600)
}
