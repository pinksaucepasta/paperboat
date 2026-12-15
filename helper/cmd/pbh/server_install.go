package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/relay/selfhost"
)

// Official helper packages receive the server-mode images at build time, like the relay and edge images.
var defaultServerImage, defaultProxyImage string

// serverMode reports whether install should take the server path: --server was given, or the state directory
// already holds a server installation (a rerun or a self-update runs plain `pbh install`).
func serverMode(args []string) bool {
	dir := defaultState
	for i, arg := range args {
		name, value, hasValue := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		switch {
		case name == "server" && (!hasValue || value == "true") && strings.HasPrefix(arg, "-"):
			return true
		case name == "state-dir" && hasValue:
			dir = value
		case name == "state-dir" && i+1 < len(args):
			dir = args[i+1]
		}
	}
	return containers.ServerInstalled(dir)
}

func installServer(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError) // the install help paragraph covers --server
	fs.Bool("server", false, "install the Paperboat server (control plane and its HTTPS proxy) against an existing PostgreSQL")
	for _, name := range []string{"relay", "edge", "both"} { // defined only to refuse them with a reason
		fs.Bool(name, false, "not on a server host: run it on a separate host")
	}
	tls := fs.String("tls", "", "acme: Let's Encrypt certificates (api.<domain> and get.<domain> must resolve here, ports 80 and 443 open to the internet); internal: the proxy's own CA, for private or LAN installs (default acme)")
	addEnvFileFlags(fs)
	addUpgradeFlags(fs)
	dir := fs.String("state-dir", defaultState, "protected installation directory")
	noService := fs.Bool("no-service", false, "write the configuration without starting anything (isolated testing)")
	images := containers.ServerImages{}
	fs.StringVar(&images.Server, "server-image", defaultServerImage, "server container image")
	fs.StringVar(&images.Proxy, "proxy-image", defaultProxyImage, "Caddy container image")
	if done, err := parseFlags(fs, args, out); done {
		return err
	}
	if fs.NArg() != 0 {
		return usage("unexpected install arguments")
	}
	for _, name := range []string{"relay", "edge", "both"} {
		if fs.Lookup(name).Value.String() == "true" {
			return commandError("this host runs the Paperboat server (one systemd service, one state directory, and port 443 with its HTTPS proxy): install --" + name + " on a separate host")
		}
	}
	if err := containers.CheckHost(); err != nil {
		return fmt.Errorf("%w: %w", commandError("unsupported self-host operating system"), err)
	}
	if !*noService && os.Geteuid() != 0 {
		return elevated(ctx, append([]string{"install"}, args...), out)
	}
	if !*noService && *dir != defaultState {
		return commandError("system service requires default state directory")
	}
	if !*noService {
		if err := servicePackageReady(filepath.Join(defaultBinaries, "pbh")); err != nil {
			return err
		}
	}
	if _, err := selfhost.ReadConfig(*dir); err == nil {
		return commandError("this host already runs a relay or edge; install the server on its own host (both need port 443)")
	}
	envFile, err := envFileFromFlags(fs, *dir)
	if err != nil {
		return err
	}
	upgrade, err := upgradeFromFlags(fs)
	if err != nil {
		return err
	}
	previous, existing, err := existingServerConfig(*dir, envFile)
	if err != nil {
		return err
	}
	if !existing && envFile.content == nil {
		return usage("--env-file is required: the server's settings, KEY=VALUE lines (helper/README.md \"Server\")")
	}
	c := previous
	if envFile.content != nil {
		c.Domain, c.Email = envFile.domain, envFile.email
	}
	if *tls != "" || !existing {
		c.TLS = *tls
	}
	if c.TLS == "" {
		c.TLS = containers.TLSACME
	}
	c.Images = images // their defaults are this pbh release's own, so a rerun after a self-update upgrades
	return applyServerInstall(ctx, serverInstall{dir: *dir, config: c, previous: previous, existing: existing, secrets: envFile.secrets, envFile: envFile,
		upgrade: upgrade, schemaSkewOK: fs.Lookup("schema-skew-ok").Value.String() == "true"}, *noService, out)
}

// existingServerConfig loads the installation a rerun upgrades. Its identity (domain, email) is kept for good: a
// settings file naming another is refused before anything changes.
func existingServerConfig(dir string, e envFileChange) (containers.ServerConfig, bool, error) {
	c, err := containers.LoadServerConfig(dir)
	if errors.Is(err, os.ErrNotExist) {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	if e.content != nil && (e.domain != c.Domain || e.email != c.Email) {
		return c, true, commandError(fmt.Sprintf("this installation's PAPERBOAT_DOMAIN is %s and PAPERBOAT_OPERATOR_EMAIL %s; they cannot change", c.Domain, c.Email))
	}
	return c, true, nil
}

// writeServerSecrets stores the secrets given to this run, each owner-only.
func writeServerSecrets(dir string, secrets map[string]string) error {
	for name, value := range secrets {
		if err := containers.WriteServerSecret(dir, name, value); err != nil {
			return commandError(err.Error())
		}
	}
	return nil
}
