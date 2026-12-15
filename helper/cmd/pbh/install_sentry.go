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

// Error reporting is off until the owner gives a DSN of their own Sentry or GlitchTip (both speak the same DSN).
// Install stores it in the protected state directory, where the containers read it by path; a rerun replaces or
// removes it. The DSN is a project key for sending events, not a credential that reads anything.
func addSentryFlags(fs *flag.FlagSet) {
	fs.String("sentry-dsn", "", "DSN URL of your Sentry or GlitchTip project to report errors to (a rerun replaces it; without one nothing is reported)")
	fs.Bool("remove-sentry-dsn", false, "stop reporting errors: delete the stored DSN")
}

// sentryChange is what install does to the stored DSN: nothing, store dsn, or remove it.
type sentryChange struct {
	dsn    string
	remove bool
}

func sentryFromFlags(fs *flag.FlagSet) (sentryChange, error) {
	dsn, remove := strings.TrimSpace(fs.Lookup("sentry-dsn").Value.String()), fs.Lookup("remove-sentry-dsn").Value.String() == "true"
	if dsn != "" && remove {
		return sentryChange{}, usage("give --sentry-dsn or --remove-sentry-dsn, not both")
	}
	if dsn == "" {
		return sentryChange{remove: remove}, nil
	}
	u, err := url.Parse(dsn)
	if err != nil || len(dsn) > 4096 || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.ContainsAny(dsn, "\r\n\x00 ") {
		return sentryChange{}, usage("--sentry-dsn must be one DSN URL such as https://key@host/1")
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

// result is the DSN file's content after apply (nil: none), for checking a server before anything is written.
func (s sentryChange) result(dir string) []byte {
	switch {
	case s.dsn != "":
		return []byte(s.dsn + "\n")
	case s.remove:
		return nil
	}
	data, err := os.ReadFile(filepath.Join(dir, containers.SentryDSNFile))
	if err != nil {
		return nil
	}
	return data
}
