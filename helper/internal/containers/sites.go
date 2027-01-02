package containers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Other websites on the server's machine share port 443 by name: each file in SitesFolder is Caddy configuration of the owner's.
// pbh apply checks the files and keeps what passed; the proxy only ever loads that copy, so an edit that is not checked yet, or
// broken, changes nothing that runs.

// SitesFolder is where the owner puts them. A variable so tests use their own directory.
var SitesFolder = "/etc/paperboat/sites"

const maxSiteBytes = 64 << 10

// Site is one of the owner's files as pbh apply accepted it.
type Site struct {
	File  string   `json:"file"`
	Text  string   `json:"text"`
	Hosts []string `json:"hosts"`
}

// SitesFile is the list of the accepted sites.
func SitesFile(dir string) string { return filepath.Join(dir, "server", "sites.json") }

// SiteFiles are the owner's files, by name.
func SiteFiles() []string {
	files, _ := filepath.Glob(filepath.Join(SitesFolder, "*.caddy")) // the pattern is a good one
	return files
}

// AcceptedSites are the sites the last pbh apply accepted.
func AcceptedSites(dir string) ([]Site, error) {
	data, err := os.ReadFile(SitesFile(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var sites []Site
	if err == nil {
		err = json.Unmarshal(data, &sites)
	}
	if err != nil {
		return nil, fmt.Errorf("the accepted websites could not be read, run pbh apply: %w", err)
	}
	return sites, nil
}

// SaveSites has the proxy of dir serve sites from its next start or reload on, and makes the folder for the owner.
func SaveSites(dir string, sites []Site) error {
	if err := os.MkdirAll(SitesFolder, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(sites)
	if err != nil {
		return err
	}
	return WritePrivateFile(SitesFile(dir), data)
}

// ReadSites reads and checks the owner's files for the proxy of c. The error names every file that cannot be used and why; own are
// the names Paperboat uses besides those of c, each with everything below it.
func ReadSites(ctx context.Context, dir string, c ServerConfig, own ...string) ([]Site, error) {
	domain := c.PartsDomain()
	own = append(own, c.APIHost(), c.downloadHost(), c.ConsoleHost(), c.AdminHost(), c.FilesHost(), "errors."+domain, c.Tracker,
		"tunnel."+c.Domain, "runtime."+domain, "local."+domain, "challenges."+domain)
	var sites []Site
	var refused []error
	for _, path := range SiteFiles() {
		site, err := readSite(ctx, dir, path, c, own)
		if err == nil {
			err = checkSites(ctx, dir, c, append(slices.Clone(sites), site))
		}
		if err != nil {
			refused = append(refused, fmt.Errorf("%s: %w", path, err))
			continue
		}
		sites = append(sites, site)
	}
	return sites, errors.Join(refused...)
}

func readSite(ctx context.Context, dir, path string, c ServerConfig, own []string) (Site, error) {
	site := Site{File: filepath.Base(path)}
	info, err := os.Stat(path)
	if err != nil {
		return site, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxSiteBytes {
		return site, fmt.Errorf("it must be a file of at most %d KiB", maxSiteBytes>>10)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return site, err
	}
	site.Text = strings.TrimRight(string(data), "\n") + "\n"
	adapted, err := runCaddy(ctx, dir, c, "adapt", site.Text)
	if err != nil {
		return site, err
	}
	servers, err := caddyServers(adapted)
	if err != nil {
		return site, err
	}
	for _, server := range servers {
		for _, route := range server.Routes {
			if len(route.Match) == 0 {
				return site, errors.New("every website in it needs a name, such as www.example.com")
			}
			for _, match := range route.Match {
				if len(match.Host) == 0 {
					return site, errors.New("every website in it needs a name, such as www.example.com")
				}
				site.Hosts = append(site.Hosts, match.Host...)
			}
		}
	}
	if len(site.Hosts) == 0 {
		return site, errors.New("there is no website in it")
	}
	for _, host := range site.Hosts {
		if !ValidDomain(host) {
			return site, fmt.Errorf("%s is not a whole name in small letters, such as www.example.com", host)
		}
		for _, name := range own {
			if name != "" && (host == name || strings.HasSuffix(host, "."+name)) {
				return site, fmt.Errorf("Paperboat itself uses the name %s", host)
			}
		}
	}
	slices.Sort(site.Hosts)
	site.Hosts = slices.Compact(site.Hosts)
	return site, nil
}

// checkSites has Caddy check the proxy's whole configuration with sites in it, and that they only listen where Paperboat's own
// names do: another port may be taken, and then Caddy would load nothing at all.
func checkSites(ctx context.Context, dir string, c ServerConfig, sites []Site) error {
	web := map[string]string{}
	for _, p := range c.webParts(dir) {
		web[p.role] = "127.0.0.1:" + p.ports[0]
	}
	config := proxyConfig(c, dir, serverRoute{Serving: serverSlots["a"]}, web, sites)
	var adapted []byte
	for _, command := range []string{"validate", "adapt"} {
		var err error
		if adapted, err = runCaddy(ctx, dir, c, command, config); errors.Is(err, errNotChecked) {
			return err
		} else if err != nil { // its line numbers are those of the whole configuration
			return errors.New("it does not go together with the rest of the proxy's configuration: " + configLine.ReplaceAllString(err.Error(), ""))
		}
	}
	servers, err := caddyServers(adapted)
	if err != nil {
		return err
	}
	listen := ":443"
	if c.BehindEdge {
		listen = localHTTPS
	}
	for _, server := range servers {
		for _, address := range server.Listen {
			if address != listen {
				return errors.New("write only the name of the website, without http://, a port or bind: it is served over https on port 443")
			}
		}
	}
	return nil
}

var configLine = regexp.MustCompile(`line \d+: `)

// usableSites are the accepted sites the proxy can load now. A broken one, whose certificate file is gone for example, is left out. One
// that Docker cannot check in time stays: it passed before, and route notices when the proxy does not take it.
func usableSites(ctx context.Context, dir string, c ServerConfig, out io.Writer) []Site {
	sites, err := AcceptedSites(dir)
	if err != nil {
		fmt.Fprintln(out, "No other website is served:", err)
		return nil
	}
	if len(sites) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := checkSites(ctx, dir, c, sites); err == nil || errors.Is(err, errNotChecked) {
		return sites
	}
	var usable []Site
	for _, site := range sites {
		if err := checkSites(ctx, dir, c, append(slices.Clone(usable), site)); err != nil && !errors.Is(err, errNotChecked) {
			fmt.Fprintf(out, "%s is left out, its websites are not served: %s\n", filepath.Join(SitesFolder, site.File), err)
			continue
		}
		usable = append(usable, site)
	}
	return usable
}

// certifySites has the proxy behind the edge ask for the certificates of the sites again: it asked when it loaded them, before the
// edge passed their names on, and the certificate authority found nothing at the name.
func certifySites(ctx context.Context, dir string) error {
	if sites, _ := AcceptedSites(dir); len(sites) == 0 {
		return nil
	}
	return reloadProxy(ctx, serverContainer(installationOwner(dir), "proxy"), "--force")
}

// CertifyDownloads has the proxy ask for the certificate of the download name again, where there is one: it asked when it started,
// before the name had a record.
func CertifyDownloads(ctx context.Context, dir string, c ServerConfig) error {
	if !c.publishesReleases() {
		return nil
	}
	return reloadProxy(ctx, serverContainer(installationOwner(dir), "proxy"), "--force")
}

// withoutSites takes sites out of the proxy's configuration as it was written, which holds each one's text as it is.
func withoutSites(config string, sites []Site) string {
	for _, site := range sites {
		config = strings.Replace(config, site.Text, "", 1)
	}
	return config
}

type caddyServer struct {
	Listen []string `json:"listen"`
	Routes []struct {
		Match []struct {
			Host []string `json:"host"`
		} `json:"match"`
	} `json:"routes"`
}

func caddyServers(adapted []byte) (map[string]caddyServer, error) {
	var config struct {
		Apps struct {
			HTTP struct {
				Servers map[string]caddyServer `json:"servers"`
			} `json:"http"`
		} `json:"apps"`
	}
	if err := json.Unmarshal(adapted, &config); err != nil {
		return nil, fmt.Errorf("the proxy's answer about it was not understood: %w", err)
	}
	return config.Apps.HTTP.Servers, nil
}

// errNotChecked: Docker did not run the check, which says nothing about the configuration.
var errNotChecked = errors.New("it could not be checked")

// runCaddy has the proxy's image adapt or validate config, with the mounts and limits the proxy has and no network. Tests replace it.
var runCaddy = func(ctx context.Context, dir string, c ServerConfig, command, config string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// A file, not stdin: Docker can lose the end of a piped stdin, and caddy then waits for it until the deadline.
	// In the installation's folder: the service's own /tmp is private, Docker does not see it.
	folder, err := "", os.MkdirAll(dir, 0o700)
	if err == nil {
		folder, err = os.MkdirTemp(dir, "check-")
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errNotChecked, err)
	}
	defer os.RemoveAll(folder)
	file := filepath.Join(folder, "Caddyfile")
	// The container's root has no right to pass by file permissions; the folder keeps other users out.
	if err := errors.Join(os.WriteFile(file, []byte(config), 0o400), os.Chmod(file, 0o444)); err != nil {
		return nil, fmt.Errorf("%w: %w", errNotChecked, err)
	}
	name := "paperboat-" + filepath.Base(folder)
	args := []string{"run", "--rm", "--name", name, "--network", "none", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--read-only",
		"--mount", mountBind(file, checkedConfig, true)}
	for _, folder := range []string{"/config", "/data", "/tmp"} {
		args = append(args, "--tmpfs", folder+":rw,nosuid,nodev,size=16m")
	}
	args = append(append(args, sitesMount()...), c.Images.Proxy, "caddy", command, "--config", checkedConfig, "--adapter", "caddyfile")
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out bytes.Buffer
	said := &lineTail{}
	cmd.Stdout, cmd.Stderr = &out, said
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil { // killing the client leaves its container running
			cleanup, done := context.WithTimeout(context.Background(), commandTimeout)
			defer done()
			_, _ = docker(cleanup, "rm", "--force", name)
		}
		line := strings.TrimPrefix(strings.TrimPrefix(said.lastLine(), "Error: "), "adapting config using caddyfile: ")
		if exit := (*exec.ExitError)(nil); ctx.Err() != nil || line == "" || !errors.As(err, &exit) || exit.ExitCode() >= 125 {
			return nil, fmt.Errorf("%w: caddy %s: %w (%s)", errNotChecked, command, err, line)
		}
		return nil, errors.New(strings.ReplaceAll(line, checkedConfig+":", "line "))
	}
	return out.Bytes(), nil
}

const checkedConfig = "/etc/paperboat/check.Caddyfile"

// sitesMount lets the owner's files name others beside them, such as a certificate.
func sitesMount() []string {
	if info, err := os.Stat(SitesFolder); err != nil || !info.IsDir() {
		return nil // Docker starts nothing with a folder that is not there
	}
	return []string{"--mount", mountBind(SitesFolder, "/etc/paperboat/sites", true)}
}
