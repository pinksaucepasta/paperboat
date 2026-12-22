//go:build e2etest

package main

import (
	"errors"
	"flag"
	"path/filepath"
	"time"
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
	_, err := mintRoot(*out, 30*24*time.Hour)
	return err
}
