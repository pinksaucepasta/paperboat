package containers

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// The console, the admin panel or the file storage on a machine without the server: its container and Caddy, nothing else. They run as beside the
// server (web.go), with a configuration of their own and the certificate the server makes for the machine (proxycert).

const pagesFile = "pages.json"

// IsPage reports whether part is one of the pages, which can move between machines.
func IsPage(part installation.Part) bool {
	return part == installation.Console || part == installation.Admin
}

// CanLeave reports whether part can be taken out of the settings file again: a page, and what the server also has elsewhere or goes without.
func CanLeave(part installation.Part) bool {
	return IsPage(part) || part == installation.Storage || part == installation.Tracker
}

// PagesInstalled reports whether dir runs pages without the server.
func PagesInstalled(dir string) bool { return fileExists(filepath.Join(dir, pagesFile)) }

// PagesConfig is the configuration of a machine that serves pages of the installation whose API is at server. What the server's settings
// say about names comes later, from the server (applyPages in cmd/pbh).
func PagesConfig(server string, images ServerImages, storage, tracker, internalCA, behindEdge bool) (ServerConfig, error) {
	host, ok := strings.CutPrefix(server, "https://")
	c := ServerConfig{PagesOnly: true, API: host, Domain: cmp.Or(installation.PartsDomain(host, ""), host), TLS: TLSACME, Images: images, Storage: storage, BehindEdge: behindEdge}
	if internalCA {
		c.TLS = TLSInternal
	}
	if tracker {
		c.Tracker = "errors." + c.PartsDomain() // until the server's machine says its name
	}
	if !ok || !ValidDomain(host) {
		return c, fmt.Errorf("the server's address %s must be https:// and a DNS name, so that the pages can have their names", server)
	}
	return c, c.Validate()
}

// SavePages stores c. controlCA, the server's own CA when it has one, is copied to where the page's user can read it.
func SavePages(dir string, c ServerConfig, controlCA string) error {
	if err := errors.Join(c.Validate(), c.checkNames()); err != nil {
		return err
	}
	if key, err := ConsoleKey(dir, false); (err != nil || key == "") && c.Images.Console+c.Images.Admin != "" {
		return errors.New("this machine has no key for its visitors' addresses: run pbh apply on the server's machine, then remove this one in the admin panel and add it again")
	}
	if controlCA != "" {
		ca, err := os.ReadFile(controlCA)
		if err == nil {
			err = writePublicFile(pageCAFile(dir), ca)
		}
		if err != nil {
			return err
		}
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return WritePrivateFile(filepath.Join(dir, pagesFile), data)
}

// LoadProxyConfig is what the HTTPS proxy of this machine serves: beside the server, or pages alone. os.ErrNotExist without either.
func LoadProxyConfig(dir string) (ServerConfig, error) {
	c, err := LoadServerConfig(dir)
	if !errors.Is(err, os.ErrNotExist) {
		return c, err
	}
	data, err := readPrivateFile(filepath.Join(dir, pagesFile), maxServerConfigBytes)
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(data, &c); err != nil || !c.PagesOnly {
		return c, errors.New("the configuration of the pages is damaged; run pbh apply")
	}
	return c, c.Validate()
}

// RemovePages takes the pages off this machine; restart has the service run what is left.
func RemovePages(ctx context.Context, dir string, restart func(context.Context, string) error) error {
	if err := os.Remove(filepath.Join(dir, pagesFile)); err != nil {
		return err
	}
	if err := restart(ctx, dir); err != nil {
		return err
	}
	return TeardownServer(ctx, dir, true)
}

func pageCAFile(dir string) string { return filepath.Join(dir, "server", "page-ca.crt") }

const pageCAInContainer = "/etc/paperboat-ca.crt"

// pageServerArgs is how a page reaches the server, on this machine or wherever its name points to, and the server's own CA if it has one.
func (c ServerConfig) pageServerArgs(dir string) []string {
	var args []string
	ca := pageCAFile(dir)
	if !c.PagesOnly {
		args, ca = []string{"--add-host", c.APIHost() + ":127.0.0.1"}, ProxyCAFile(dir)
	}
	if !c.PagesOnly && c.TLS != TLSInternal || !fileExists(ca) {
		return args
	}
	return append(args, "--mount", mountBind(ca, pageCAInContainer, true), "--env", "NODE_EXTRA_CA_CERTS="+pageCAInContainer)
}

// ServePages runs the pages of a machine without the server until ctx ends or the proxy stops. Like ServeServer it adopts what runs and
// leaves it running for the next service.
func ServePages(ctx context.Context, dir string, out io.Writer) (result error) {
	unlock, err := lockOwner(dir)
	if err != nil {
		return err
	}
	defer unlock()
	c, err := LoadProxyConfig(dir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(ProxyCertificateDir(dir), 0o700); err != nil {
		return err
	}
	s := &serverRuntime{dir: dir, c: c, owner: installationOwner(dir), journald: journaldAvailable(ctx), out: out}
	s.status("starting", "", "")
	if c.Storage {
		go s.keepStorage(ctx)
	} else if err := stopOwned(ctx, serverContainer(s.owner, "storage"), s.owner, serverStopSeconds); err != nil { // its files stay
		fmt.Fprintln(out, "The file storage was not stopped:", err)
	}
	if c.Tracker != "" {
		go s.keepTracker(ctx)
	} else if err := stopOwned(ctx, serverContainer(s.owner, "tracker"), s.owner, serverStopSeconds); err != nil { // likewise
		fmt.Fprintln(out, "The error tracker was not stopped:", err)
	}
	defer func() {
		if ctx.Err() != nil {
			result = nil
		} else if result != nil {
			s.status("failed", "", result.Error())
		}
	}()
	if err := s.serveWeb(ctx, serverRoute{}); err != nil {
		return err
	}
	fmt.Fprintln(out, "HTTPS proxy serves "+strings.Join(c.Hosts(), " and "))
	s.status("ready", "", "")
	return s.supervise(ctx)
}

// ClaimPages tells the server that the pages this machine got with its last line answer here, so their names may point to it, and gives
// it the keys of the file storage it got.
func ClaimPages(ctx context.Context, dir string) error {
	m, err := LoadMachine(dir)
	if err != nil || len(m.Taking) == 0 {
		return err
	}
	isStorage := func(part installation.Part) bool { return part == installation.Storage }
	in := map[string]any{"serve": slices.DeleteFunc(slices.Clone(m.Taking), isStorage)}
	if slices.ContainsFunc(m.Taking, isStorage) {
		keys, err := readStorageKeys(dir)
		if err != nil {
			return err
		}
		in["storage"] = installation.StorageKeys{Region: storageRegion, Bucket: keys.Bucket, AccessKey: keys.AccessKey, SecretKey: keys.SecretKey}
	}
	if err := m.post(ctx, dir, pagesPath, in, &struct{}{}); err != nil {
		return err
	}
	m.Taking = nil
	return m.save(dir)
}

// PageSettings asks the server for the settings of the pages on this machine, by their names in the settings file, and for what its error
// tracker needs, nil until the server has it.
func (m Machine) PageSettings(ctx context.Context, dir string) (map[string]string, *installation.TrackerSetup, error) {
	var out struct {
		Data struct {
			Settings map[string]string          `json:"settings"`
			Tracker  *installation.TrackerSetup `json:"tracker"`
		} `json:"data"`
	}
	err := m.post(ctx, dir, pagesPath, struct{}{}, &out)
	return out.Data.Settings, out.Data.Tracker, err
}

// ForgetNode removes the node from the local machine record. The server has
// no endpoint for a machine to deregister its node (the pages endpoint
// accepts pages only), so the record is corrected here; the node's record
// on the server is removed in the console or the admin panel, as pbh
// uninstall already asks.
func (m Machine) ForgetNode(dir string) (Machine, error) {
	gone := func(part installation.Part) bool { return part == installation.Node }
	m.Parts, m.Taking = slices.DeleteFunc(m.Parts, gone), slices.DeleteFunc(m.Taking, gone)
	return m, m.save(dir)
}

// LeaveParts tells the server that this machine no longer runs parts that CanLeave.
func (m Machine) LeaveParts(ctx context.Context, dir string, parts []installation.Part) (Machine, error) {
	if err := m.post(ctx, dir, pagesPath, map[string][]installation.Part{"leave": parts}, &struct{}{}); err != nil {
		return m, err
	}
	gone := func(part installation.Part) bool { return slices.Contains(parts, part) }
	m.Parts, m.Taking = slices.DeleteFunc(m.Parts, gone), slices.DeleteFunc(m.Taking, gone)
	return m, m.save(dir)
}

const pagesPath = "/v1/selfhost/installation/pages"
