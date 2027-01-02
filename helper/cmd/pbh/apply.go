package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/database"
	"github.com/pinksaucepasta/paperboat/helper/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/helper/internal/steps"
	"github.com/pinksaucepasta/paperboat/shared/dnsrecords/companies"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/spf13/cobra"
)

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
	slices.SortFunc(here, inOrder)
	return slices.Compact(here), nil
}

// inOrder sorts parts as pbh starts them.
func inOrder(a, b installation.Part) int {
	return slices.Index(installation.Parts, a) - slices.Index(installation.Parts, b)
}

func partNames(list []installation.Part) string {
	names := make([]string, len(list))
	for i, part := range list {
		names[i] = string(part)
	}
	return strings.Join(names, ",")
}

type applyOptions struct {
	src flagSource
}

// defaultedFlags reads one flag from its default when the wrapped source
// does not have it changed; every other flag passes through untouched.
type defaultedFlags struct {
	flagSource
	name, value string
}

func (d defaultedFlags) flagValue(name string) string {
	if name == d.name && !d.flagChanged(name) {
		return d.value
	}
	return d.flagSource.flagValue(name)
}

func srcBool(src flagSource, name string) bool { return src.flagValue(name) == "true" }

func applyCommandC() *cobra.Command {
	command := &cobra.Command{
		Use:   "apply",
		Short: "Make this machine what /etc/paperboat/paperboat.env says (--check only checks)",
		Long: `Make this machine what the settings file /etc/paperboat/paperboat.env says: the parts named in
PAPERBOAT_PARTS, with the settings of the server and of pbh in one file (PAPERBOAT_REGION_NAME, PAPERBOAT_REGION_ID and PAPERBOAT_NODE_ID set the first region and node ID; the IDs are fixed once created). KEY=VALUE lines with # comments, owner root,
mode 0600; a secret is NAME=value or NAME_FILE=<path>, and containers get only its path. A name nobody knows is
refused. The new server checks the file before anything changes; then it starts beside the serving one (see pbh update
--help). --server-image REF rolls out a server build that is not a signed release. --check says whether the settings are good and what would change, and changes nothing.
Needs root (it re-runs itself with sudo).`,
		Example: `  pbh apply --check
  pbh apply
  pbh apply --server-image registry.example.com/paperboat/server@sha256:<digest> --hold 10m`,
		Args: noArgsUsage("unexpected apply arguments"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return applyCommand(cmd.Context(), applyOptions{src: cmdFlags{cmd}}, cmd.OutOrStdout())
		},
	}
	fs := command.Flags()
	fs.Bool("check", false, "check the settings and say what would change, without changing anything")
	fs.String("tls", "", "acme: Let's Encrypt certificates (default); internal: the proxy's own CA, for tests")
	addUpgradeFlagsC(command)
	fs.String("state-dir", defaultState, "protected installation directory")
	fs.Bool("no-service", false, "write the configuration without starting anything (isolated testing)")
	fs.Bool("unattended", false, "nobody reads what this prints: show no key and no password (updates)")
	fs.Bool("restoring", false, "only start the server and see that it is ready; pbh restore uses it before it goes on with a restored database")
	fs.Bool("keep-websites", false, "go on past a website file that cannot be served")
	_ = fs.MarkHidden("keep-websites") // pbh restore's last step: a restore brings Paperboat back
	fs.String("server-image", "", "server container image, NAME@sha256:DIGEST or a local image ID (default: the one this pbh release lists)")
	fs.String("proxy-image", "", "Caddy container image (default: the one this pbh release lists)")
	fs.String("console-image", "", "console container image (default: the one this pbh release lists)")
	fs.String("admin-image", "", "admin panel container image (default: the one this pbh release lists)")
	fs.String("relay-image", "", "relay container image (default: the one this pbh release lists)")
	fs.String("edge-image", "", "edge container image (default: the one this pbh release lists)")
	return command
}

// applySettings makes this machine what the settings file says. With --check it only says whether the settings are good and
// what would change.
func applySettings(ctx context.Context, o applyOptions, out io.Writer) error {
	src := o.src
	check := srcBool(src, "check")
	tls := src.flagValue("tls")
	dir := src.flagValue("state-dir")
	if dir == "" {
		dir = defaultState
	}
	noService := srcBool(src, "no-service")
	unattended := srcBool(src, "unattended")
	restoring := srcBool(src, "restoring")
	images := containers.ServerImages{
		Server:  src.flagValue("server-image"),
		Proxy:   src.flagValue("proxy-image"),
		Console: src.flagValue("console-image"),
		Admin:   src.flagValue("admin-image"),
	}
	node := containers.Images{
		Relay: src.flagValue("relay-image"),
		Edge:  src.flagValue("edge-image"),
	}
	if err := containers.CheckHost(); err != nil {
		return fmt.Errorf("%w: %w", commandError("unsupported self-host operating system"), err)
	}
	if !noService {
		if os.Geteuid() != 0 {
			return elevatedHere(ctx, out)
		}
		if dir != defaultState {
			return commandError("system service requires default state directory")
		}
		if err := servicePackageReady(filepath.Join(defaultBinaries, "pbh")); err != nil {
			return err
		}
	}
	if !check {
		signal.Ignore(syscall.SIGHUP) // a dropped SSH session must not stop an upgrade half way
	}
	file, err := loadSettings()
	if err != nil {
		return err
	}
	if installArgs(dir)[0] == "install" { // no parts are named: a node that was added with an install command has none
		added, err := nodeAdded(ctx, dir, nodeLockWait)
		if err != nil {
			return err
		}
		if added {
			return applyNode(ctx, o, dir, file, node, check, noService, out)
		}
	}
	here, err := partsHere(file)
	if err != nil {
		return err
	}
	if err := releaseImages(map[string]*string{"relay": &node.Relay, "edge": &node.Edge}); err != nil {
		return err
	}
	if !slices.Contains(here, installation.Server) {
		if containers.ServerInstalled(dir) {
			return commandError("the server runs on this machine and pbh cannot take a single part away: put it back into " + installation.PartsHere + ", or run pbh uninstall")
		}
		return applyOtherMachine(ctx, dir, file, here, node, images, check, noService, unattended, out)
	}
	upgrade, err := upgradeFromFlags(src, file.Get)
	if err != nil {
		return err
	}
	previous, err := containers.LoadServerConfig(dir)
	existing := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	c := previous
	if tls != "" || !existing {
		c.TLS = tls
	}
	if c.TLS == "" {
		c.TLS = containers.TLSACME
	}
	if images.Server == "" {
		if images.Server, err = namedServerImage(file.Get(installation.ServerImage)); err != nil {
			return err
		}
	}
	if err := releaseImages(map[string]*string{"server": &images.Server, "caddy": &images.Proxy, "console": &images.Console, "admin": &images.Admin}); err != nil {
		return err
	}
	c.Tracker, c.TrackerPages = "", nil
	if slices.Contains(here, installation.Tracker) {
		c.Tracker = trackerHost(file)
		c.TrackerPages = slices.DeleteFunc([]string{images.Console, images.Admin}, func(image string) bool { return image == "" })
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
	c.Storage = slices.Contains(here, installation.Storage)
	c.OverDNS = c.TLS == containers.TLSACME && file.Get(installation.DNSProvider) != ""
	c.Email = file.Get("PAPERBOAT_OPERATOR_EMAIL")
	takeNames(&c, file)
	if existing && c.Domain != previous.Domain {
		return commandError(fmt.Sprintf("PAPERBOAT_DOMAIN is %s on this installation and cannot change", previous.Domain))
	}
	if existing && c.APIHost() != previous.APIHost() {
		return commandError(fmt.Sprintf("the API is at https://%s on this installation and %s cannot change that: its computers and servers know it by this address", previous.APIHost(), installation.APIAddress))
	}
	if err := checkPartNames(file, c.Tracker); err != nil {
		return commandError(settingsPath + ": " + err.Error())
	}
	backups, err := backupsIn(file)
	if err != nil {
		return err
	}
	if !restoring && !check && !noService {
		if err := database.Unfinished(); err != nil {
			return withMessage("a restore was cut off: run pbh restore --undo to return to what was here before", err)
		}
	}
	api := "https://" + c.APIHost()
	joined, err := joinedMachine(dir, api, here)
	if err != nil {
		return err
	}
	regionName := strings.TrimSpace(file.Get(installation.RegionName))
	regionID := strings.TrimSpace(file.Get(installation.RegionID))
	nodeID := strings.TrimSpace(file.Get(installation.NodeID))
	nodeReady, _ := selfhost.RuntimeReady(dir)
	if err := validateNodePlaceSettings(file, slices.Contains(here, installation.Node) && !nodeReady); err != nil {
		return err
	}
	// Taking the node out of PAPERBOAT_PARTS removes it from this machine
	// (see nodeRemoval); the line is printed before anything happens.
	removeNode, nodeStays, line := nodeRemoval(joined, here, unattended, check, nodeInstalled(dir), dir)
	if line != "" {
		fmt.Fprintln(out, line)
	}
	if notice := nodePlaceFixedNotice(dir, joined, regionID, nodeID); notice != "" {
		fmt.Fprintln(out, notice)
	}
	if nodeStays || removeNode {
		c.BehindEdge = true // the node is in front of the server, until removeNode has taken it away
	}
	if err := checkProxy(ctx, file, out); err != nil {
		return err
	}
	if !noService {
		if err := ensureServerImages(ctx, c, file, out); err != nil {
			return err
		}
	}
	var sites []containers.Site
	keepSites := noService
	if !noService {
		if sites, keepSites, err = readApplySites(ctx, dir, c, file, src, out); err != nil {
			return err
		}
	}
	known, err := askServer(ctx, c.Images.Server)
	if err != nil {
		return withMessage("the server image does not say which settings it reads; nothing was changed", err)
	}
	extra, err := consoleKey(dir, file, !check)
	if err != nil {
		return commandError(settingsPath + ": " + err.Error())
	}
	if err := addDNS(file, extra); err != nil {
		return commandError(settingsPath + ": " + err.Error())
	}
	address := file.Get(installation.Address)
	var names *serverNames // of a first install whose records the server makes; before anything is installed
	if !existing && !noService && !restoring && c.OverDNS {
		if address == "" {
			if address, err = publicAddress(ctx, "tcp"); err != nil {
				return err
			}
		}
		if names, err = openServerNames(ctx, extra, c.Domain, address, c.Hosts()); err != nil {
			return err
		}
		if names != nil {
			if _, err := names.missing(ctx); err != nil {
				return err
			}
		}
	}
	away, err := trackerAway(dir, file)
	if err != nil {
		return err
	}
	var certificates map[string]string
	if slices.Contains(here, installation.Database) {
		dsn, err := databaseHere(ctx, dir, file, away, !check && !noService, out)
		if err != nil {
			return err
		}
		if dsn != "" {
			extra[databaseSetting] = dsn
		}
	} else if certificates, err = databaseElsewhere(ctx, dir, file, !noService && (!check || existing), extra); err != nil {
		return err
	}
	if err := addStorage(dir, c, check, extra); err != nil {
		return err
	}
	trackers, err := addTracker(ctx, dir, c, file, away, !check && !noService, extra[databaseSetting], extra)
	if err != nil {
		return err
	}
	pages, err := pageTrackers(file, trackerHost(file), trackers)
	if err != nil {
		return commandError(settingsPath + ": " + err.Error())
	}
	env, err := serverSettings(file, extra, containers.ServerSecretsDir(dir), known)
	if err != nil {
		return commandError(settingsPath + ": " + err.Error())
	}
	maps.Copy(env.secrets, certificates)
	if env.pages, err = pageSettings(file, pages); err != nil {
		return commandError(settingsPath + ": " + err.Error())
	}
	if check {
		if now, err := containers.AcceptedSites(dir); err == nil && !reflect.DeepEqual(now, sites) && len(now)+len(sites) > 0 {
			fmt.Fprintf(out, "The websites in %s are good. pbh apply puts their changes into effect.\n", containers.SitesFolder)
		}
		return checkSettings(ctx, dir, c, env, out)
	}
	return withSettings(ctx, dir, file, func() error {
		if c.Storage && !noService {
			steps.Say(out, "Starting the file storage")
			if err := containers.StartStorage(ctx, dir); err != nil {
				return withMessage("the file storage did not start: "+err.Error()+" (pbh logs storage)", err)
			}
		}
		machine := machineInstall{dir: dir, server: api, address: address, regionName: regionName, regionID: regionID, nodeID: nodeID, parts: here, images: node, removeNode: removeNode}
		if c.TLS == containers.TLSInternal {
			machine.controlCA = containers.ProxyCAFile(dir)
		}
		join := func(ctx context.Context) error {
			_, _, err := joinMachine(ctx, &machine, out)
			return err
		}
		if err := installServer(ctx, serverInstall{dir: dir, join: join, config: c, previous: previous, existing: existing, envFile: env, sites: sites, keepSites: keepSites,
			upgrade: upgrade, restoring: restoring, databaseHere: databaseIn(file), schemaSkewOK: srcBool(src, "schema-skew-ok")}, noService, out); err != nil {
			return err
		}
		if err := containers.WriteShownSettings(dir, append(shownSettings(file, known), shownPageTrackers(pages)...)); err != nil || noService || restoring {
			return err
		}
		// The server serves: nothing after this may take it back.
		if err := applyMachine(ctx, machine, out); err != nil {
			return servedError{err}
		}
		if c.BehindEdge { // the edge starts only now, and nobody gets in before it listens
			if err := waitPublicHTTPS(ctx, dir, c, publicHTTPS, serverHTTPSTimeout); err != nil {
				return servedError{err}
			}
		}
		if names != nil {
			if err := names.wait(ctx); err != nil {
				return servedError{err}
			}
			if err := containers.CertifyDownloads(ctx, dir, c); err != nil { // the proxy tries again by itself, only later
				fmt.Fprintln(out, "The certificate of the download name comes later: the proxy did not reload (pbh logs proxy).")
			}
		}
		if err := containers.ClaimPages(ctx, dir); err != nil { // a page that came back from another machine
			return servedError{joinError(err)}
		}
		if !existing && !unattended { // the link is a key to the admin panel
			firstScreen(ctx, dir, c, databaseIn(file), out)
		}
		if err := protect(ctx, dir, file, c.Images.Server, backups, unattended, out); err != nil {
			return servedError{err}
		}
		ports := ""
		if c.BehindEdge {
			node, err := waitNodeConfig(ctx, dir, nodeLockWait) // its service may just have started
			if err != nil {
				return servedError{withMessage("could not read the node's installation in "+dir+"; check that folder and run pbh apply again", err)}
			}
			ports = openPorts(node, out)
		}
		if !existing && !unattended {
			lastLines(c, ports, out)
		} else {
			fmt.Fprint(out, ports)
		}
		if !noService && dir == defaultState {
			installManuals(out)
		}
		return nil
	})
}

// applyNode is pbh apply on a node that was added with an install command: pbh install takes the settings file over there.
func applyNode(ctx context.Context, o applyOptions, dir string, file *settings.File, images containers.Images, check, noService bool, out io.Writer) error {
	var foreign []string
	o.src.visitChanged(func(name, value string) {
		if !slices.Contains([]string{"check", "state-dir", "no-service", "unattended", "relay-image", "edge-image"}, name) {
			foreign = append(foreign, "--"+name)
		}
	})
	if len(foreign) > 0 {
		return usage("this machine runs a node and no server; leave out " + strings.Join(foreign, ", "))
	}
	if err := checkProxy(ctx, file, out); err != nil {
		return err
	}
	if check {
		if _, err := (sentryChange{}).fromSettings(); err != nil {
			return err
		}
		fmt.Fprintln(out, "The settings are good.")
		return nil
	}
	// install's own default for the flag apply does not have (claim-listen),
	// without reporting it as given: a stored listen address must not look
	// changed. Everything else apply already would not pass is absent.
	src := defaultedFlags{flagSource: o.src, name: "claim-listen", value: fmt.Sprintf("[::]:%d", edgeports.Claim)}
	return install(ctx, installOptions{src: src, dir: dir, noService: noService, images: images}, out)
}

// consoleKey is what the server gets for the console and the admin panel, here or on another machine: the key it trusts for the visitors'
// addresses, unless the file names one, which the pages then use too. Only with write is anything stored.
func consoleKey(dir string, file *settings.File, write bool) (map[string]string, error) {
	if key, err := file.Value(containers.ConsoleKeyName); err != nil || key != "" {
		if err == nil && write {
			err = containers.WriteConsoleKey(dir, key)
		}
		return map[string]string{}, err
	}
	key, err := containers.ConsoleKey(dir, write)
	if key == "" || err != nil {
		return map[string]string{}, err
	}
	return map[string]string{containers.ConsoleKeyName: key}, nil
}

// addDNS gives the server the DNS company and its key: the fields as one JSON secret.
func addDNS(file *settings.File, extra map[string]string) error {
	name := file.Get(installation.DNSProvider)
	if name == "" {
		return nil
	}
	company, ok := companies.Lookup(name)
	if !ok {
		return fmt.Errorf("%s: Paperboat does not know the DNS company %q", installation.DNSProvider, name)
	}
	fields := map[string]string{}
	for _, field := range company.Fields {
		value, err := file.Value(dnsSetting(field.Name))
		if err != nil {
			return err
		}
		if value == "" && field.Required {
			return fmt.Errorf("%s is missing: %s needs it", dnsAnswer(field), company.Label)
		}
		if value != "" {
			fields[field.Name] = value
		}
	}
	for _, s := range file.All() { // a mistyped field would only show when the first record fails
		field, ours := strings.CutPrefix(strings.TrimSuffix(s.Name, "_FILE"), installation.DNSPrefix)
		if known := slices.ContainsFunc(company.Fields, func(f companies.Field) bool { return strings.ToUpper(f.Name) == field }); ours && !known && s.Name != installation.DNSProvider {
			return fmt.Errorf("line %d: %s has no field %s", s.Line, company.Label, s.Name)
		}
	}
	key, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	extra["PAPERBOAT_CERTIFICATES_DNS_PROVIDER"], extra["PAPERBOAT_CERTIFICATES_DNS_SETTINGS"] = name, string(key)
	return nil
}

// addStorage gives the server the storage pbh runs here. Another S3 is set in the admin panel.
func addStorage(dir string, c containers.ServerConfig, check bool, extra map[string]string) error {
	if !c.Storage {
		return nil
	}
	if _, err := os.Stat(containers.StorageFolder(dir)); check && err != nil {
		return nil // it is made when it is set up
	}
	keys, err := containers.PrepareStorage(dir)
	if err != nil {
		return err
	}
	maps.Copy(extra, keys.ServerSettings(c.FilesHost()))
	return nil
}

// publicHTTPS is where the edge of this machine listens for everybody.
const publicHTTPS = "127.0.0.1:443"

const databaseSetting = "PAPERBOAT_DATABASE_DSN"

// installDatabase is replaced by tests (it installs system packages).
var installDatabase = database.Install

// databaseHere is the connection string of the database pbh runs on this machine. It is installed only with install; otherwise it
// is the one the server uses already, "" before there is one.
func databaseHere(ctx context.Context, dir string, file *settings.File, away *awayTracker, install bool, out io.Writer) (string, error) {
	if file.Get(databaseSetting)+file.Get(databaseSetting+"_FILE") != "" {
		return "", commandError(fmt.Sprintf("%s names the database on this machine and %s another one: take one of them out of %s", installation.PartsHere, databaseSetting, settingsPath))
	}
	if !install {
		return containers.ReadServerSecret(dir, containers.SecretFile(databaseSetting))
	}
	if away != nil {
		own := file.Get(installation.Address)
		if m, err := containers.LoadMachine(dir); own == "" && err == nil {
			own = m.Address
		}
		return openDatabase(ctx, away, own, out)
	}
	dsn, err := installDatabase(ctx, out)
	if err != nil {
		return "", fmt.Errorf("%w: %w", commandError("the database could not be set up: "+err.Error()), err)
	}
	return dsn, nil
}

// shownSettings is the file for the admin panel. A value is shown only when it is known to be no secret.
func shownSettings(file *settings.File, known containers.ServerSettingNames) []installation.ShownSetting {
	shown := []installation.ShownSetting{}
	for _, s := range file.All() {
		name, isFile := strings.CutSuffix(s.Name, "_FILE")
		hidden := isFile || slices.Contains(known.Secrets, name) || !installation.PbhReads(name) && !slices.Contains(known.Plain, name) || name == installation.RegistryToken || name == installation.StatusAdminToken || name == installation.TrackerDatabase ||
			strings.HasSuffix(name, "_PROXY") && strings.Contains(s.Value, "@")
		hidden = hidden || strings.HasPrefix(name, installation.DNSPrefix) && name != installation.DNSProvider
		if strings.HasPrefix(name, backupPrefix) { // one line for each place, without its keys
			if !strings.HasSuffix(name, "_TYPE") {
				continue
			}
			s.Value, hidden = describePlace(file, strings.TrimSuffix(name, "TYPE")), false
		}
		if name == sentryDSN { // where it is, without its key
			s.Value, hidden = shownTracker(file), false
		}
		if hidden {
			s.Value = ""
		}
		if slices.Contains(installation.PageSettings, name) {
			value, err := file.Value(name)
			s.Value, hidden = value, err != nil
		}
		shown = append(shown, installation.ShownSetting{Name: name, Value: s.Value, Secret: hidden})
	}
	return shown
}

// checkSettings is pbh apply --check: the new server checks the settings itself, on a copy.
func checkSettings(ctx context.Context, dir string, c containers.ServerConfig, env envFileChange, out io.Writer) error {
	if err := c.Validate(); err != nil {
		return commandError(settingsPath + ": " + err.Error())
	}
	if !containers.ServerInstalled(dir) {
		fmt.Fprintf(out, "The names and the form of the settings are good. pbh apply sets this machine up for %s; the server checks their values then.\n", c.Domain)
		return nil
	}
	staged, discard, err := containers.StageServerInputs(dir, env.secrets, env.content)
	if err != nil {
		return err
	}
	defer discard()
	if containers.ServingServerSpec(ctx, dir) == containers.ServerSpec(ctx, dir, c, staged) {
		fmt.Fprintln(out, "The settings are good and already in use.")
		return nil
	}
	if _, err := checkServer(ctx, dir, c, staged); err != nil {
		return serverRefusal(err)
	}
	fmt.Fprintln(out, "The settings are good. pbh apply starts a new server beside the present one and moves everyone over to it.")
	return nil
}

// readApplySites checks the owner's websites for apply. An update or a restore goes on past a broken file and keeps the websites
// of the last apply.
func readApplySites(ctx context.Context, dir string, c containers.ServerConfig, file *settings.File, src flagSource, out io.Writer) ([]containers.Site, bool, error) {
	own := []string{file.Get(installation.TunnelDomain), file.Get(installation.RuntimeDomain), file.Get(installation.LocalAccessDomain)}
	if node, err := selfhost.ReadConfig(dir); err == nil {
		own = append(own, node.EndpointHost, node.TunnelDomain, node.RuntimeDomain)
	}
	sites, err := containers.ReadSites(ctx, dir, c, own...)
	if err == nil {
		return sites, false, nil
	}
	if !srcBool(src, "unattended") && !srcBool(src, "restoring") && !srcBool(src, "keep-websites") {
		return nil, false, withMessage("a website of yours cannot be served; nothing was changed. "+err.Error(), err)
	}
	fmt.Fprintf(out, "No change to your websites in %s was taken over: %s\nCorrect or remove each file named here, then run pbh apply.\n",
		containers.SitesFolder, err)
	return sites, true, nil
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
