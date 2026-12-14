package main

import (
	"errors"
	"flag"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

// Error reporting is off until the owner gives a DSN (Sentry, GlitchTip: both speak the same DSN). Install copies it
// into the protected state directory, where the containers read it by path; a rerun replaces or removes it.
func addSentryFlags(fs *flag.FlagSet) {
	fs.String("sentry-dsn-file", "", "file holding a Sentry or GlitchTip DSN to report errors to (a rerun replaces it; without one nothing is reported)")
	fs.Bool("remove-sentry-dsn", false, "stop reporting errors: delete the stored DSN")
}

// sentryChange is what install does to the stored DSN: nothing, store dsn, or remove it.
type sentryChange struct {
	dsn    string
	remove bool
}

func sentryFromFlags(fs *flag.FlagSet) (sentryChange, error) {
	path, remove := fs.Lookup("sentry-dsn-file").Value.String(), fs.Lookup("remove-sentry-dsn").Value.String() == "true"
	if path != "" && remove {
		return sentryChange{}, usage("give --sentry-dsn-file or --remove-sentry-dsn, not both")
	}
	if path == "" {
		return sentryChange{remove: remove}, nil
	}
	data, err := readTrustFile(trustFile{label: "Sentry DSN file"}, path)
	if err != nil {
		return sentryChange{}, err
	}
	dsn := strings.TrimSpace(string(data))
	u, err := url.Parse(dsn)
	if err != nil || len(dsn) > 4096 || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.ContainsAny(dsn, "\r\n\x00 ") {
		return sentryChange{}, commandError("the Sentry DSN file " + path + " must hold one DSN URL such as https://key@host/1")
	}
	return sentryChange{dsn: dsn}, nil
}

func (s sentryChange) apply(dir string) error {
	path := filepath.Join(dir, containers.SentryDSNFile)
	switch {
	case s.dsn != "":
		return containers.WritePrivateFile(path, []byte(s.dsn+"\n"))
	case s.remove:
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
