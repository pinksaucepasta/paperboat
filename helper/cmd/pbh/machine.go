package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/helper/internal/steps"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// machineInstall adds this machine to its installation and sets up its node, after the server on it, if any, serves.
type machineInstall struct {
	dir, server string // server is the API's address
	controlCA   string // the server's own CA, when its certificates come from one
	address     string // PAPERBOAT_ADDRESS
	regionName  string // PAPERBOAT_REGION_NAME
	regionID    string // PAPERBOAT_REGION_ID
	nodeID      string // PAPERBOAT_NODE_ID
	code        string // of the install command; the server's own machine makes one itself
	parts       []installation.Part
	images      containers.Images
	pages       *containers.ServerConfig // the console, the admin panel, the file storage or several of them, on a machine without the server
	file        *settings.File
	removeNode  bool // the settings file no longer names the node, which the machine record lists: take it off
}

// joinedMachine is who this machine is, nil before it joined. A part that runs here and is not in parts any more is refused; only
// a page, the file storage, the error tracker or the node can be taken away (pbh apply removes the node then).
func joinedMachine(dir, server string, parts []installation.Part) (*containers.Machine, error) {
	m, err := containers.LoadMachine(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, commandError(err.Error() + ": run pbh uninstall, then set the machine up again")
	}
	if server, err = containers.ServerAddress(server); err != nil { // as the machine kept it
		return nil, commandError(err.Error())
	}
	if m.ServerURL != server {
		return nil, commandError(fmt.Sprintf("this machine belongs to %s; run pbh uninstall before it joins another server", m.ServerURL))
	}
	for _, part := range m.Parts {
		if !slices.Contains(parts, part) && !containers.CanLeave(part) && part != installation.Node {
			return nil, commandError(fmt.Sprintf("the %s runs on this machine and pbh cannot take a single part away: put it back into %s, or run pbh uninstall", part, installation.PartsHere))
		}
	}
	return &m, nil
}

func applyMachine(ctx context.Context, in machineInstall, out io.Writer) error {
	if in.pages != nil { // before the line is used up
		if err := ensureServerImages(ctx, *in.pages, in.file, out); err != nil {
			return err
		}
	}
	m, ready, err := joinMachine(ctx, &in, out)
	if err != nil {
		return err
	}
	if in.pages != nil {
		started := time.Now()
		if err := applyPages(ctx, in, m, ready, out); err != nil {
			return err
		}
		// Until the service has them, the pages from before still answer.
		if _, err := waitServerReady(ctx, in.dir, "", started, serverInstallTimeout, out); err != nil {
			return err
		}
		return servePages(ctx, in, out)
	}
	runsNode := slices.Contains(in.parts, installation.Node)
	if containers.PagesInstalled(in.dir) { // the last page was taken away
		if err := containers.RemovePages(ctx, in.dir, restartService); err != nil {
			return withMessage("the page was not taken off this machine completely; run pbh apply again", err)
		}
	}
	switch {
	case !runsNode && !containers.ServerInstalled(in.dir):
		if in.removeNode { // the settings file no longer names the node: take it off this machine
			if err := removeNode(ctx, in.dir, out); err != nil {
				return err
			}
			return nil
		}
		return installService(ctx) // it reports and watches
	case !runsNode:
		if in.removeNode {
			return removeNode(ctx, in.dir, out)
		}
		return nil
	case ready:
		return updateNodeImages(ctx, in, out)
	}
	return setUpNode(ctx, in, m, out)
}

// applyPages starts the pages of a machine without the server, and its node too when it runs one.
func applyPages(ctx context.Context, in machineInstall, m containers.Machine, ready bool, out io.Writer) error {
	if in.removeNode {
		in.pages.BehindEdge = true // the node is in front of the pages, until removeNode has taken it away
	}
	if !containers.PagesInstalled(in.dir) && !in.pages.BehindEdge {
		for _, port := range []string{":80", ":443"} {
			if err := portFree(port); err != nil {
				return err
			}
		}
	}
	from, tracker, err := m.PageSettings(ctx, in.dir)
	if err != nil {
		return joinError(err)
	}
	file, err := pagesFile(in.file, from)
	if err != nil {
		return err
	}
	texts, err := pageSettings(file, nil)
	if err != nil {
		return err
	}
	for page, text := range texts {
		if err := containers.WritePrivateFile(containers.PageSettingsFile(in.dir, page), text); err != nil {
			return err
		}
	}
	api, domain := in.pages.API, in.pages.Domain
	takeNames(in.pages, file)
	in.pages.API, in.pages.Domain = api, cmp.Or(in.pages.Domain, domain) // a server without a settings file names none
	if in.pages.Tracker != "" {
		if err := takeTracker(ctx, in.dir, m, in.pages, tracker, out); err != nil {
			return err
		}
		if in.pages.TrackerPages, err = trackerPages(); err != nil {
			return err
		}
	}
	if in.pages.Storage {
		if _, err := containers.PrepareStorage(in.dir); err != nil {
			return withMessage(err.Error(), err)
		}
	}
	if err := containers.SavePages(in.dir, *in.pages, in.controlCA); err != nil {
		return withMessage("the pages could not be set up: "+err.Error(), err)
	}
	if err := restartService(ctx, in.dir); err != nil {
		return err
	}
	switch {
	case in.removeNode:
		return removeNode(ctx, in.dir, out)
	case !in.pages.BehindEdge:
		return nil
	case ready:
		return updateNodeImages(ctx, in, out)
	}
	return setUpNode(ctx, in, m, out)
}

// servePages waits until the pages answer here with their certificate and then has the server point their names here. Until then
// everybody stays with the machine that had them.
func servePages(ctx context.Context, in machineInstall, out io.Writer) error {
	address := in.pages.HTTPSAddress()
	if in.pages.BehindEdge {
		address = publicHTTPS
	}
	steps.Say(out, "Getting the certificates")
	if err := waitPublicHTTPS(ctx, in.dir, *in.pages, address, serverHTTPSTimeout); err != nil {
		return err
	}
	if err := claimPages(ctx, in.dir, out); err != nil {
		return joinError(err)
	}
	for _, host := range in.pages.Hosts() {
		fmt.Fprintln(out, "Ready: https://"+host)
	}
	return nil
}

// storageNameWait is how long the server may take to reach a new file storage under its name, which was just made.
const storageNameWait = 10 * time.Minute

// claimPages asks again while the server cannot use the storage of this machine yet, or is away.
func claimPages(ctx context.Context, dir string, out io.Writer) error {
	said := ""
	for deadline := time.Now().Add(storageNameWait); ; {
		err := containers.ClaimPages(ctx, dir)
		var refused containers.JoinRefused
		waitsFor := "Waiting until the server reaches the file storage"
		if containers.ServerAway(err) {
			waitsFor = "Waiting until the server answers"
		} else if !errors.As(err, &refused) || refused.Code != "join_storage" {
			return err
		}
		if time.Now().After(deadline) {
			return err
		}
		steps.Say(out, waitsFor)
		if err.Error() != said {
			said = err.Error()
			fmt.Fprintf(out, "Not yet: %s\n", shown(err))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(joinRetry):
		}
	}
}

// pagesHere is what a machine without the server needs for the pages and the file storage among parts, nil without any.
func pagesHere(server, controlCA string, parts []installation.Part, images containers.ServerImages) (*containers.ServerConfig, error) {
	wanted := map[string]*string{}
	for part, image := range map[installation.Part]*string{installation.Console: &images.Console, installation.Admin: &images.Admin} {
		if slices.Contains(parts, part) {
			wanted[string(part)] = image
		} else {
			*image = ""
		}
	}
	storage, tracker := slices.Contains(parts, installation.Storage), slices.Contains(parts, installation.Tracker)
	if len(wanted) == 0 && !storage && !tracker {
		return nil, nil
	}
	wanted["caddy"] = &images.Proxy
	if err := releaseImages(wanted); err != nil {
		return nil, err
	}
	for part, image := range wanted {
		if *image == "" {
			return nil, commandError(fmt.Sprintf("this pbh names no image for the %s; use the release installer", part))
		}
	}
	images.Server = ""
	c, err := containers.PagesConfig(server, images, storage, tracker, controlCA != "", slices.Contains(parts, installation.Node))
	if err != nil {
		return nil, commandError(err.Error())
	}
	return &c, nil
}

// joinMachine makes this machine and its parts known to the server and finds its address. ready: its node is set up already.
func joinMachine(ctx context.Context, in *machineInstall, out io.Writer) (m containers.Machine, ready bool, err error) {
	known, err := joinedMachine(in.dir, in.server, in.parts)
	if err != nil {
		return m, false, err
	}
	m = containers.Machine{ServerURL: in.server}
	if known != nil {
		m = *known
	}
	m.ControlCA = in.controlCA
	ready, err = selfhost.RuntimeReady(in.dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return m, ready, err
	}
	runsNode := slices.Contains(in.parts, installation.Node)
	missing := m.Missing(in.parts)
	if known != nil && runsNode && !ready && (in.address != "" && in.address != m.Address || in.regionID != "" && m.Node != nil && in.regionID != m.Node.Region || in.nodeID != "" && in.nodeID != nodeHostLabel(m.Node)) {
		missing = in.parts // the server claims the node where, in which region and under the ID the machine said: say it again
	}
	if in.address == "" && len(missing) == 0 {
		in.address = m.Address
	}
	if in.address == "" && (len(missing) > 0 || runsNode && !ready) {
		if in.address, err = publicAddress(ctx, "tcp"); err != nil {
			return m, ready, fmt.Errorf("%w: %w", commandError("could not detect this machine's IP address: set "+installation.Address+" in "+settingsPath+" and run pbh apply again"), err)
		}
	}
	if len(missing) > 0 {
		if in.code == "" && !containers.ServerInstalled(in.dir) {
			return m, ready, commandError(fmt.Sprintf("adding %s to this machine needs an install command: in the admin panel open Servers and choose Add server", partNames(missing)))
		}
		if in.code == "" {
			if in.code, err = containers.LocalCode(ctx, in.dir, missing); err != nil {
				return m, ready, commandError(err.Error())
			}
		}
		name, err := os.Hostname()
		if err != nil {
			return m, ready, err
		}
		if m, err = containers.JoinInstallation(ctx, in.dir, m, in.code, name, in.address, version, in.regionName, in.regionID, in.nodeID); err != nil {
			return m, ready, joinError(err)
		}
		if missing := m.Missing(in.parts); len(missing) > 0 {
			return m, ready, commandError(fmt.Sprintf("the install command does not add %s, which %s names", partNames(missing), installation.PartsHere))
		}
		fmt.Fprintf(out, "Machine added as %s\n", name)
	}
	gone := slices.DeleteFunc(slices.Clone(m.Parts), func(part installation.Part) bool {
		return !containers.CanLeave(part) || slices.Contains(in.parts, part)
	})
	if len(gone) > 0 {
		if m, err = m.LeaveParts(ctx, in.dir, gone); err != nil {
			return m, ready, joinError(err)
		}
	}
	return m, ready, nil
}

// nodeLockWait is how long pbh apply waits for the node's service, which holds the node's lock for a moment after a restart.
const nodeLockWait = 10 * time.Second

func waitNodeConfig(ctx context.Context, dir string, wait time.Duration) (selfhost.Config, error) {
	c, err := selfhost.WaitConfig(ctx, dir, wait)
	var busy *selfhost.BusyError
	if errors.As(err, &busy) {
		holder := busy.Holder
		if holder == "" {
			holder = "another process"
		}
		return c, fmt.Errorf("%w: %w", commandError(holder+" is still changing this machine's node; wait for it to finish and run pbh apply again"), err)
	}
	return c, err
}

// nodeAdded is whether this machine has a node's configuration; an error means that somebody else is changing it.
func nodeAdded(ctx context.Context, dir string, wait time.Duration) (bool, error) {
	_, err := waitNodeConfig(ctx, dir, wait)
	var busy *selfhost.BusyError
	if errors.As(err, &busy) {
		return false, err
	}
	return err == nil, nil
}

// updateNodeImages moves the node to the images of this pbh.
func updateNodeImages(ctx context.Context, in machineInstall, out io.Writer) error {
	if now, err := containers.LoadImages(in.dir); err != nil || now == in.images {
		return err
	}
	c, err := waitNodeConfig(ctx, in.dir, nodeLockWait)
	if err != nil {
		return err
	}
	if err := ensureRuntimeImages(ctx, in.images, []string{"relay", "tunnel"}, out); err != nil {
		return err
	}
	return installRuntimeImages(ctx, in.dir, c, in.images, false)
}

// setUpNode starts a new node and has the server claim it. One that fails leaves nothing of the node, so the next try is a new one.
func setUpNode(ctx context.Context, in machineInstall, m containers.Machine, out io.Writer) (err error) {
	if m.Node == nil {
		return commandError("the server did not say how the node of this machine is set up")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		return commandError("Docker is required; install it and run pbh apply again")
	}
	if err := requireNft(); err != nil {
		return err
	}
	if err := ensureRuntimeImages(ctx, in.images, []string{"relay", "tunnel"}, out); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), serverRollbackTimeout)
			defer cancel()
			err = errors.Join(err, dropNode(recovery, in.dir, out))
		}
	}()
	if nodeInstalled(in.dir) { // an earlier try that was cut off
		if err := dropNode(ctx, in.dir, out); err != nil {
			return err
		}
	}
	c := selfhost.Config{Name: in.address, EndpointHost: m.Node.EndpointHost, Listen: fmt.Sprintf("[::]:%d", edgeports.Claim),
		TunnelDomain: m.Node.TunnelDomain, RuntimeDomain: m.Node.RuntimeDomain, BrowserAccess: true}
	if c.EndpointHost == "" {
		c.EndpointHost = in.address
	}
	if err := edgeports.CheckRouteDomains(c.TunnelDomain, c.RuntimeDomain); err != nil {
		return err
	}
	for _, v := range edgeports.NodeComponents("both") {
		c.Components = append(c.Components, selfhost.Component{Capability: v.Capability, TCPPort: v.TCP, QUICPort: v.QUIC, Region: m.Node.Region, FailureDomain: in.address})
	}
	if err := checkClaimListen(c.Listen); err != nil {
		return err
	}
	if in.controlCA != "" {
		if c.ControlCA, err = stageTrustFile(in.dir, controlCAFile, in.controlCA); err != nil {
			return err
		}
	}
	if err := selfhost.Initialize(in.dir, c); err != nil {
		return err
	}
	if err := installRuntimeImages(ctx, in.dir, c, in.images, false); err != nil {
		return err
	}
	if err := setupHostNetwork(ctx, execCommander, defaultHostPaths(in.dir), out, c); err != nil {
		return err
	}
	if !containers.ServerInstalled(in.dir) { // on the server's machine it is the last line of pbh apply
		fmt.Fprint(out, openPorts(c, out))
	}
	return completeJoin(ctx, func(ctx context.Context, _, code string) error { return m.ClaimNode(ctx, in.dir, code) }, in.dir,
		"Node added", out)
}

// hostNetworkRemover is removeHostNetwork with the real host paths; tests
// point it at a fake host.
var hostNetworkRemover = func(ctx context.Context, dir string, out io.Writer) error {
	return removeHostNetwork(ctx, execCommander, defaultHostPaths(dir), out)
}

// nodeRemoval decides whether pbh apply takes the node off this machine.
// It happens only when the machine record lists the node and the settings
// file (here) names other parts but not it; --unattended never removes it,
// and a node installation the record does not know is left alone, with a
// line saying so. The returned line is printed before anything happens.
func nodeRemoval(known *containers.Machine, here []installation.Part, unattended, check, nodeHere bool, dir string) (remove bool, stays bool, line string) {
	if known != nil && slices.Contains(known.Parts, installation.Node) && !slices.Contains(here, installation.Node) {
		if unattended && !check {
			return false, true, "The settings file no longer names the node, but --unattended never removes it; it keeps running. Run pbh apply yourself to remove it."
		}
		return true, false, "Removing the node from this machine; tunnels through it stop."
	}
	if nodeHere && !slices.Contains(here, installation.Node) {
		return false, false, fmt.Sprintf("pbh apply: found a node installation in %s that the machine record does not list, so it was left as it is. Add node to PAPERBOAT_PARTS to manage it with pbh apply again, or run pbh uninstall to remove everything.", filepath.Join(dir, "selfhost.json"))
	}
	return false, false, ""
}

// removeNode takes a claimed node off this machine because the settings file no longer names it: its
// containers, firewall rules and files go and the machine record forgets it; the server keeps serving 443.
// The proxy configuration is read first, so a failure there stops nothing; a stopped service is started
// again even on failure. A node not fully removed stays recorded and the next pbh apply takes it away.
func removeNode(ctx context.Context, dir string, out io.Writer) error {
	if _, err := containers.LoadProxyConfig(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if _, err := stopServices(ctx, systemctlCommand, systemUnitDir); err != nil {
		return err
	}
	err := errors.Join(containers.Teardown(ctx, dir), hostNetworkRemover(ctx, dir, out))
	if err == nil {
		err = errors.Join(removeNodeFiles(dir), serveItself(dir))
	}
	if err == nil {
		var m containers.Machine
		if m, err = containers.LoadMachine(dir); err == nil {
			_, err = m.ForgetNode(dir)
		}
	}
	return errors.Join(err, installService(ctx))
}

// serveItself gives port 443 back to the server or the pages of this machine, which waited behind its node.
func serveItself(dir string) error {
	c, err := containers.LoadProxyConfig(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	c.BehindEdge = false
	if c.PagesOnly {
		return containers.SavePages(dir, c, "")
	}
	return containers.SaveServerConfig(dir, c)
}

// removeNodeFiles deletes only the node's own files in dir: its
// configuration, runtime images, claim certificate and staged trust
// copies. The installation number, the error flood state and everything
// of the server stay.
func removeNodeFiles(dir string) error {
	var errs []error
	for _, name := range []string{"selfhost.json", "images.json", "tls.crt", "tls.key", ".selfhost.lock"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	}
	for _, entry := range entries {
		if name := entry.Name(); strings.HasPrefix(name, controlCAFile.kind+"-") && strings.HasSuffix(name, ".pem") {
			if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// dropNode removes a node that nobody claimed. The server of this machine, which waited behind it, serves port 443 itself again.
func dropNode(ctx context.Context, dir string, out io.Writer) error {
	if _, err := stopServices(ctx, systemctlCommand, systemUnitDir); err != nil {
		return err
	}
	errs := []error{containers.Teardown(ctx, dir), removeHostNetwork(ctx, execCommander, defaultHostPaths(dir), out), discardFreshInstall(dir)}
	if _, err := containers.LoadProxyConfig(dir); errors.Is(err, fs.ErrNotExist) {
		_, err := removeMainUnit(ctx, systemctlCommand, systemUnitDir) // nothing runs here any more
		return errors.Join(append(errs, err)...)
	}
	return errors.Join(append(errs, serveItself(dir), installService(ctx))...)
}

// installMachine is pbh install with the line of the admin panel's Servers: the parts and the server's address go into the
// settings file, then the machine joins.
func installMachine(ctx context.Context, src flagSource, dir, api, code string, images containers.Images, noService bool, out io.Writer) error {
	if noService {
		return usage("this install command needs the service: run it without --no-service")
	}
	ca := src.flagValue("control-ca")
	parts, err := containers.CodeParts(ctx, api, ca, code)
	if err != nil {
		return joinError(err)
	}
	if err := runnable(parts); err != nil {
		return err
	}
	file, err := settings.Load(settingsPath)
	if errors.Is(err, os.ErrNotExist) {
		file, err = settings.Parse("# This machine's part of Paperboat. After a change run: pbh apply\n")
	}
	if err != nil {
		return commandError(err.Error())
	}
	if file.Get(installation.PartsHere) != "" {
		here, err := partsHere(file)
		if err != nil {
			return err
		}
		for _, part := range here {
			if !slices.Contains(parts, part) {
				parts = append(parts, part)
			}
		}
	}
	server, err := containers.ServerAddress(api)
	if err != nil {
		return commandError(err.Error())
	}
	if _, err := joinedMachine(dir, server, parts); err != nil {
		return err
	}
	pages, err := pagesHere(server, ca, parts, containers.ServerImages{})
	if err != nil {
		return err
	}
	if slices.Contains(parts, installation.Database) {
		if _, _, err := databaseClients(file); err != nil || !databaseIn(file) {
			return commandError("this command adds a database that is already set up on the machine: run pbh here first, choose Join my existing installation and Database, then run the command again")
		}
	}
	if err := errors.Join(file.Set(installation.PartsHere, partNames(parts)), file.Set(installation.ServerAddress, server)); err != nil {
		return err
	}
	if host := src.flagValue("endpoint-host"); host != "" {
		if err := file.Set(installation.Address, host); err != nil {
			return err
		}
	}
	if err := file.Save(settingsPath); err != nil {
		return err
	}
	if ca != "" { // kept: the file the line named may go
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if ca, err = stageTrustFile(dir, mainCAFile, ca); err != nil {
			return err
		}
	}
	if _, err := setupJournal(ctx, pbhSetting, out); err != nil {
		return commandError("the log size setting is invalid: " + err.Error())
	}
	return withSettings(ctx, dir, file, func() error {
		return applyMachine(ctx, machineInstall{dir: dir, server: server, controlCA: ca, address: file.Get(installation.Address), code: code, parts: parts, images: images, pages: pages, file: file}, out)
	})
}

// applyOtherMachine is pbh apply on a machine that does not run the server.
func applyOtherMachine(ctx context.Context, dir string, file *settings.File, parts []installation.Part, images containers.Images, pageImages containers.ServerImages, check, noService, unattended bool, out io.Writer) error {
	if err := runnable(parts); err != nil {
		return err
	}
	server := strings.TrimRight(file.Get(installation.ServerAddress), "/")
	alone := databaseAlone(file)
	if server == "" && !slices.Equal(parts, []installation.Part{installation.Database}) {
		return commandError(fmt.Sprintf("%s is missing: this machine does not run the server, so it has to know its address", installation.ServerAddress))
	}
	for _, s := range file.All() {
		if !installation.PbhReads(strings.TrimSuffix(s.Name, "_FILE")) && !errorTracker(s.Name) {
			return commandError(fmt.Sprintf("%s: line %d: %s belongs in the settings file of the machine that runs the server", settingsPath, s.Line, s.Name))
		}
	}
	var m *containers.Machine
	if server != "" {
		var err error
		if m, err = joinedMachine(dir, server, parts); err != nil {
			return err
		}
	}
	regionName := strings.TrimSpace(file.Get(installation.RegionName))
	regionID := strings.TrimSpace(file.Get(installation.RegionID))
	nodeID := strings.TrimSpace(file.Get(installation.NodeID))
	if err := validateNodePlaceSettings(file, false); err != nil {
		return err
	}
	// Taking the node out of PAPERBOAT_PARTS removes it from this machine
	// (see nodeRemoval), as in applyCommand.
	removeNode, nodeStays, line := nodeRemoval(m, parts, unattended, check, nodeInstalled(dir), dir)
	if line != "" {
		fmt.Fprintln(out, line)
	}
	if notice := nodePlaceFixedNotice(dir, m, regionID, nodeID); notice != "" {
		fmt.Fprintln(out, notice)
	}
	pageParts := parts
	if nodeStays {
		pageParts = append(slices.Clone(parts), installation.Node) // it stays in front of the pages
	}
	if alone {
		_, backups := backupsIn(file)
		_, _, clients := databaseClients(file)
		if err := errors.Join(backups, clients); err != nil {
			return err
		}
	}
	in := machineInstall{dir: dir, server: server, address: file.Get(installation.Address), regionName: regionName, regionID: regionID, nodeID: nodeID, parts: parts, images: images, file: file, removeNode: removeNode}
	if m != nil {
		in.controlCA, in.server = m.ControlCA, m.ServerURL
	}
	var err error
	if in.pages, err = pagesHere(in.server, in.controlCA, pageParts, pageImages); err != nil {
		return err
	}
	if check || noService {
		fmt.Fprintln(out, "The settings are good.")
		return nil
	}
	if _, err := setupJournal(ctx, pbhSetting, out); err != nil {
		return commandError("the log size setting is invalid: " + err.Error())
	}
	if err := checkProxy(ctx, file, out); err != nil {
		return err
	}
	return withSettings(ctx, dir, file, func() error {
		if alone {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return err
			}
			if err := applyDatabaseAlone(ctx, file, unattended, out); err != nil {
				return err
			}
		}
		if server == "" {
			return nil // it joins with the line of the admin panel, once there is one
		}
		return applyMachine(ctx, in, out)
	})
}

// validateNodePlaceSettings checks PAPERBOAT_REGION_NAME, PAPERBOAT_REGION_ID and PAPERBOAT_NODE_ID.
// When require is true (a new node on the server's machine), any missing setting is refused by name.
func validateNodePlaceSettings(file *settings.File, require bool) error {
	regionName := strings.TrimSpace(file.Get(installation.RegionName))
	regionID := strings.TrimSpace(file.Get(installation.RegionID))
	nodeID := strings.TrimSpace(file.Get(installation.NodeID))
	if require {
		for _, pair := range [][2]string{{installation.RegionName, regionName}, {installation.RegionID, regionID}, {installation.NodeID, nodeID}} {
			if pair[1] == "" {
				return commandError(fmt.Sprintf("%s is missing: set it in %s before running pbh apply", pair[0], settingsPath))
			}
		}
	}
	if regionName != "" {
		if _, err := installation.ValidRegionName(regionName); err != nil {
			return commandError(fmt.Sprintf("%s: %s: %s", settingsPath, installation.RegionName, err.Error()))
		}
	}
	if regionID != "" && (!installation.ValidNodeID(regionID) || len(regionID) > installation.NodeIDMax-2) {
		return commandError(fmt.Sprintf("%s: %s must use lowercase letters, digits and dashes, start with a letter, and be at most %d characters", settingsPath, installation.RegionID, installation.NodeIDMax-2))
	}
	if nodeID != "" {
		if regionID != "" {
			if err := installation.ValidateFullNodeID(regionID, nodeID); err != nil {
				return commandError(fmt.Sprintf("%s: %s: %s", settingsPath, installation.NodeID, err.Error()))
			}
		} else if !installation.ValidNodeID(nodeID) {
			return commandError(fmt.Sprintf("%s: %s must use lowercase letters, digits and dashes, start with a letter, and be at most %d characters", settingsPath, installation.NodeID, installation.NodeIDMax))
		}
	}
	return nil
}

func nodeHostLabel(n *containers.NodeSetup) string {
	if n == nil {
		return ""
	}
	return dnsHostLabel(n.EndpointHost)
}

func dnsHostLabel(host string) string {
	if host == "" {
		return ""
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return ""
	}
	id, _, hasDot := strings.Cut(host, ".")
	if !hasDot {
		return ""
	}
	return id
}

// nodePlaceFixedNotice returns a single sentence when PAPERBOAT_REGION_ID or PAPERBOAT_NODE_ID differs from the node that already exists here.
func nodePlaceFixedNotice(dir string, m *containers.Machine, wantRegion, wantNode string) string {
	if wantRegion == "" && wantNode == "" {
		return ""
	}
	if ready, err := selfhost.RuntimeReady(dir); err != nil || !ready {
		return ""
	}
	existingNode, existingRegion := "", ""
	if c, err := selfhost.ReadConfig(dir); err == nil {
		existingNode = dnsHostLabel(c.EndpointHost)
		if len(c.Components) > 0 {
			existingRegion = c.Components[0].Region
		}
	}
	if existingNode == "" && m != nil {
		existingNode = nodeHostLabel(m.Node)
	}
	if existingRegion == "" && m != nil && m.Node != nil {
		existingRegion = m.Node.Region
	}
	if wantRegion != "" && existingRegion != "" && wantRegion != existingRegion {
		return fmt.Sprintf("The region ID and node ID are fixed once the node exists (region %s, node %s); changing them takes removing and adding the node.", existingRegion, existingNode)
	}
	if wantNode != "" && existingNode != "" && wantNode != existingNode {
		return fmt.Sprintf("The node ID is fixed once the node exists (it is %s); changing it takes removing and adding the node.", existingNode)
	}
	return ""
}

// runnable refuses parts that only run on the server's machine.
func runnable(parts []installation.Part) error {
	for _, part := range parts {
		if !slices.Contains(installation.AwayParts, part) {
			return commandError(fmt.Sprintf("the %s only runs on the server's machine; take it out of %s", part, installation.PartsHere))
		}
	}
	return nil
}
