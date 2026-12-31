package main

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/spf13/cobra"
)

// The relay and the edge report to the server they are connected to, or to the GlitchTip whose DSN the owner gives (any Sentry-protocol server takes the same DSN).
// Install stores it in the protected state directory, where the containers read it by path; a rerun replaces or
// removes it. The DSN is a project key for sending events, not a credential that reads anything.
func addSentryFlagsC(command *cobra.Command) {
	command.Flags().String("sentry-dsn", "", "DSN URL of your GlitchTip project to report errors to (a rerun replaces it; without one the relay and the edge report to the server they are connected to)")
	command.Flags().Bool("remove-sentry-dsn", false, "delete the stored DSN: errors go to the server the node is connected to again")
}

// sentryChange is what install does to the stored DSN: nothing, store dsn, or remove it.
type sentryChange struct {
	dsn    string
	remove bool
	off    bool // the settings file switches the reports to the server off
}

func sentryFromFlags(src flagSource) (sentryChange, error) {
	dsn, remove := strings.TrimSpace(src.flagValue("sentry-dsn")), src.flagValue("remove-sentry-dsn") == "true"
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

// fromSettings puts the error tracker the settings file names in the place of s, whatever PAPERBOAT_TELEMETRY says, which is about
// pbh's reports to Paperboat and the node's to its server. A file without one leaves the stored DSN alone: the install command or a deploy gave it.
func (s sentryChange) fromSettings() (sentryChange, error) {
	file, err := settings.Load(settingsPath)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, commandError(err.Error())
	}
	dsn, err := file.Value(sentryDSN)
	if err != nil {
		return s, commandError(settingsPath + ": " + err.Error())
	}
	if dsn = strings.TrimSpace(dsn); dsn == "" {
		s.off = telemetryOff(file)
		return s, nil
	}
	if s != (sentryChange{}) {
		return s, commandError(settingsPath + " names " + sentryDSN + ": change it there")
	}
	return sentryChange{dsn: dsn}, nil
}

func (s sentryChange) apply(dir string) error {
	if _, err := containers.WriteReportsOff(dir, s.off); err != nil {
		return err
	}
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
