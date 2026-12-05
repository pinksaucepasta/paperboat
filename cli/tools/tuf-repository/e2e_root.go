//go:build e2etest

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

// e2e-root -out DIR mints the end-to-end suite's throwaway root (a fresh root key, discarded, and one online key for
// targets, snapshot and timestamp, threshold one): DIR/root.json and DIR/online.key (the base64 seed that
// PAPERBOAT_TUF_ONLINE_KEY takes). Only an e2etest build has it; release builds never set that tag.
var e2eCommands = map[string]func([]string) error{"e2e-root": e2eRoot}

func e2eRoot(args []string) error {
	fs := flag.NewFlagSet("e2e-root", flag.ContinueOnError)
	out := fs.String("out", "", "absent output directory")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || !filepath.IsAbs(*out) {
		return errors.New("usage: paperboat-tuf e2e-root -out /absolute/new/dir")
	}
	_, rootKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	_, online, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	root := metadata.Root(time.Now().UTC().Add(30 * 24 * time.Hour))
	root.Signed.ConsistentSnapshot = true
	for _, role := range []string{"root", "targets", "snapshot", "timestamp"} {
		private := online
		if role == "root" {
			private = rootKey
		}
		key, err := metadata.KeyFromPublicKey(private.Public())
		if err != nil {
			return err
		}
		if err := root.Signed.AddKey(key, role); err != nil {
			return err
		}
	}
	signer, err := signature.LoadSigner(rootKey, crypto.Hash(0))
	if err != nil {
		return err
	}
	if _, err := root.Sign(signer); err != nil {
		return err
	}
	if err := os.Mkdir(*out, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*out, "root.json"), mustMetadataBytes(root), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(*out, "online.key"), []byte(base64.RawStdEncoding.EncodeToString(online.Seed())), 0o600)
}
