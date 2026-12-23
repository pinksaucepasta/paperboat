package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/parts"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// Official helper packages receive the server images at build time, like the relay and edge images.
var defaultServerImage, defaultProxyImage string

// partRunners are the parts pbh runs beside the server.
var partRunners = map[installation.Part]parts.Part{}

// partsHere are the parts PAPERBOAT_PARTS puts on this machine, in the order pbh starts them.
func partsHere(file *settings.File) ([]installation.Part, error) {
	var here []installation.Part
	for _, name := range strings.Split(file.Get(installation.PartsHere), ",") {
		part := installation.Part(strings.TrimSpace(name))
		if part == "" {
			continue
		}
		if !slices.Contains(installation.Parts, part) {
			return nil, commandError(fmt.Sprintf("%s: %q is not a part; the parts are %s", installation.PartsHere, part, partNames(installation.Parts)))
		}
		here = append(here, part)
	}
	if len(here) == 0 {
		return nil, commandError(installation.PartsHere + " is missing: name the parts this machine runs, from " + partNames(installation.Parts))
	}
	slices.SortFunc(here, func(a, b installation.Part) int {
		return slices.Index(installation.Parts, a) - slices.Index(installation.Parts, b)
	})
	return slices.Compact(here), nil
}

func partNames(list []installation.Part) string {
	names := make([]string, len(list))
	for i, part := range list {
		names[i] = string(part)
	}
	return strings.Join(names, ",")
}

// applyCommand is `pbh apply`: it makes this machine what the settings file says. With --check it only says whether the
// settings are good and what would change.
func applyCommand(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	check := fs.Bool("check", false, "check the settings and say what would change, without changing anything")
	tls := fs.String("tls", "", "acme: Let's Encrypt certificates (default); internal: the proxy's own CA, for tests")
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
		return usage("unexpected apply arguments")
	}
	if err := containers.CheckHost(); err != nil {
		return fmt.Errorf("%w: %w", commandError("unsupported self-host operating system"), err)
	}
	if !*noService {
		if os.Geteuid() != 0 {
			return elevated(ctx, append([]string{"apply"}, args...), out)
		}
		if *dir != defaultState {
			return commandError("system service requires default state directory")
		}
		if err := servicePackageReady(filepath.Join(defaultBinaries, "pbh")); err != nil {
			return err
		}
	}
	file, err := loadSettings()
	if err != nil {
		return err
	}
	here, err := partsHere(file)
	if err != nil {
		return err
	}
	upgrade, err := upgradeFromFlags(fs, file.Get)
	if err != nil {
		return err
	}
	previous, err := containers.LoadServerConfig(*dir)
	existing := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	c := previous
	if *tls != "" || !existing {
		c.TLS = *tls
	}
	if c.TLS == "" {
		c.TLS = containers.TLSACME
	}
	c.Images = images // their defaults are this pbh release's own, so applying after a self-update upgrades
	c.Domain, c.Email = file.Get("PAPERBOAT_DOMAIN"), file.Get("PAPERBOAT_OPERATOR_EMAIL")
	if existing && c.Domain != previous.Domain {
		return commandError(fmt.Sprintf("PAPERBOAT_DOMAIN is %s on this installation and cannot change", previous.Domain))
	}
	if *check {
		return checkSettings(ctx, *dir, c, file, out)
	}
	given, err := applyParts(ctx, *dir, c, file, here, out)
	if err != nil {
		return err
	}
	env, err := serverSettings(file, given, containers.ServerSecretsDir(*dir))
	if err != nil {
		return commandError(settingsPath + ": " + err.Error())
	}
	return applyServerInstall(ctx, serverInstall{dir: *dir, config: c, previous: previous, existing: existing, envFile: env,
		upgrade: upgrade, schemaSkewOK: fs.Lookup("schema-skew-ok").Value.String() == "true"}, *noService, out)
}

// applyParts runs what the server needs before it: the database and the file storage. It returns the settings they give it.
func applyParts(ctx context.Context, dir string, c containers.ServerConfig, file *settings.File, here []installation.Part, out io.Writer) (map[string]string, error) {
	given := map[string]string{}
	machine := parts.Machine{StateDir: dir, Domain: c.Domain, Settings: file}
	for _, part := range here {
		runner, ok := partRunners[part]
		if part == installation.Server {
			continue
		}
		if !ok {
			return nil, commandError(fmt.Sprintf("this pbh cannot run the %s here; take it out of %s", part, installation.PartsHere))
		}
		values, err := runner.Apply(ctx, machine, out)
		if err != nil {
			return nil, withMessage("the "+string(part)+" could not be set up", err)
		}
		for name, value := range values {
			given[name] = value
		}
	}
	return given, nil
}

// checkSettings is pbh apply --check: the new server checks the settings itself, on a copy.
func checkSettings(ctx context.Context, dir string, c containers.ServerConfig, file *settings.File, out io.Writer) error {
	env, err := serverSettings(file, nil, containers.ServerSecretsDir(dir))
	if err != nil {
		return commandError(settingsPath + ": " + err.Error())
	}
	if err := c.Validate(); err != nil {
		return commandError(settingsPath + ": " + err.Error())
	}
	if !containers.ServerInstalled(dir) {
		fmt.Fprintf(out, "The names and the form of the settings are good. pbh apply sets this machine up for %s; the server checks their values then.\n", c.Domain)
		return nil
	}
	if err := ensureServerImages(ctx, c, out); err != nil {
		return err
	}
	staged, discard, err := containers.StageServerInputs(dir, env.secrets, env.content)
	if err != nil {
		return err
	}
	defer discard()
	if containers.ServingServerSpec(ctx, dir) == containers.ServerSpec(ctx, dir, c, staged) {
		fmt.Fprintln(out, "The settings are good and already in use. pbh apply changes nothing.")
		return nil
	}
	if _, err := checkServer(ctx, dir, c, staged); err != nil {
		return serverRefusal(err)
	}
	fmt.Fprintln(out, "The settings are good. pbh apply starts a new server beside the present one and moves everyone over to it.")
	return nil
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
