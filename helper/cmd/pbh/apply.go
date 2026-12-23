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
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/serverenv"
)

// Official helper packages receive the server images at build time, like the relay and edge images.
var defaultServerImage, defaultProxyImage, defaultConsoleImage, defaultAdminImage string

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
	fs.StringVar(&images.Console, "console-image", defaultConsoleImage, "console container image")
	fs.StringVar(&images.Admin, "admin-image", defaultAdminImage, "admin panel container image")
	relayImage := fs.String("relay-image", defaultRelayImage, "relay container image")
	edgeImage := fs.String("edge-image", defaultEdgeImage, "edge container image")
	if done, err := parseFlags(fs, args, out); done {
		return err
	}
	node := containers.Images{Relay: *relayImage, Edge: *edgeImage}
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
	if err := runnable(here, true); err != nil {
		return err
	}
	if !slices.Contains(here, installation.Server) {
		if containers.ServerInstalled(*dir) {
			return commandError("the server runs on this machine and pbh cannot take a single part away: put it back into " + installation.PartsHere + ", or run pbh uninstall")
		}
		return applyOtherMachine(ctx, *dir, file, here, node, *check, *noService, out)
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
	for part, image := range map[installation.Part]*string{installation.Console: &c.Images.Console, installation.Admin: &c.Images.Admin} {
		if !slices.Contains(here, part) {
			*image = ""
		} else if *image == "" {
			return commandError(fmt.Sprintf("this pbh names no image for the %s; use the release installer", part))
		}
	}
	c.BehindEdge = slices.Contains(here, installation.Node)
	c.Domain, c.Email = file.Get("PAPERBOAT_DOMAIN"), file.Get("PAPERBOAT_OPERATOR_EMAIL")
	if existing && c.Domain != previous.Domain {
		return commandError(fmt.Sprintf("PAPERBOAT_DOMAIN is %s on this installation and cannot change", previous.Domain))
	}
	if *check {
		return checkSettings(ctx, *dir, c, file, out)
	}
	extra, err := consoleKey(*dir, c, file, true)
	if err != nil {
		return commandError(settingsPath + ": " + err.Error())
	}
	env, err := serverSettings(file, extra, containers.ServerSecretsDir(*dir))
	if err != nil {
		return commandError(settingsPath + ": " + err.Error())
	}
	api := "https://" + c.APIHost()
	if _, err := joinedMachine(*dir, api, here); err != nil {
		return err
	}
	if err := applyServerInstall(ctx, serverInstall{dir: *dir, config: c, previous: previous, existing: existing, envFile: env,
		upgrade: upgrade, schemaSkewOK: fs.Lookup("schema-skew-ok").Value.String() == "true"}, *noService, out); err != nil {
		return err
	}
	if err := containers.WriteShownSettings(*dir, shownSettings(file)); err != nil || *noService {
		return err
	}
	machine := machineInstall{dir: *dir, server: api, address: file.Get(installation.Address), parts: here, images: node}
	if c.TLS == containers.TLSInternal {
		machine.controlCA = containers.ProxyCAFile(*dir)
	}
	return applyMachine(ctx, machine, out)
}

// consoleKey is what the server gets for a console on this machine: the key it trusts for the visitors' addresses, unless the
// file names one, which the console then uses too. Only with write is anything stored.
func consoleKey(dir string, c containers.ServerConfig, file *settings.File, write bool) (map[string]string, error) {
	if c.Images.Console == "" {
		return nil, nil
	}
	if key, err := file.Value(containers.ConsoleKeyName); err != nil || key != "" {
		if err == nil && write {
			err = containers.WriteConsoleKey(dir, key)
		}
		return nil, err
	}
	key, err := containers.ConsoleKey(dir, write)
	if key == "" || err != nil {
		return nil, err
	}
	return map[string]string{containers.ConsoleKeyName: key}, nil
}

// shownSettings is the file for the admin panel. A value is shown only when it is known to be no secret.
func shownSettings(file *settings.File) []installation.ShownSetting {
	shown := []installation.ShownSetting{}
	for _, s := range file.All() {
		name, isFile := strings.CutSuffix(s.Name, "_FILE")
		hidden := isFile || serverenv.Secret(name) || !installation.PbhReads(name) && !serverenv.Allowed(name) || name == installation.RegistryToken ||
			strings.HasSuffix(name, "_PROXY") && strings.Contains(s.Value, "@")
		for _, prefix := range []string{installation.DNSPrefix, installation.BackupToPrefix, installation.BackupAlsoPrefix, installation.StorageToS3Prefix} {
			hidden = hidden || strings.HasPrefix(name, prefix) && name != installation.DNSProvider
		}
		if hidden {
			s.Value = ""
		}
		shown = append(shown, installation.ShownSetting{Name: name, Value: s.Value, Secret: hidden})
	}
	return shown
}

// checkSettings is pbh apply --check: the new server checks the settings itself, on a copy.
func checkSettings(ctx context.Context, dir string, c containers.ServerConfig, file *settings.File, out io.Writer) error {
	extra, err := consoleKey(dir, c, file, false)
	if err != nil {
		return commandError(settingsPath + ": " + err.Error())
	}
	env, err := serverSettings(file, extra, containers.ServerSecretsDir(dir))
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
