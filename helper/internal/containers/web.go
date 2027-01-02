package containers

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// webPart is the console or the admin panel: a container of its own on loopback, behind the server's proxy.
type webPart struct {
	role, host, image string
	ports             [2]string // the serving one and the one that replaces it take turns
	env               []string
}

// webProbe answers on both without the server: the settings a page loads first.
const webProbe = "/runtime-config.js"

func webEnvFile(dir string) string { return filepath.Join(dir, "server", "console.env") }

// ConsoleKeyName is the setting with which the server knows that a visitor's address comes from its own console.
const ConsoleKeyName = "PAPERBOAT_CONSOLE_CLIENT_IP_KEY"

// webParts are the pages this machine serves; a part without an image does not run here.
func (c ServerConfig) webParts(dir string) []webPart {
	api := "https://" + c.APIHost()
	all := []webPart{
		{"console", c.ConsoleHost(), c.Images.Console, [2]string{"3100", "3101"}, []string{"--env-file", webEnvFile(dir), "--env", "PAPERBOAT_SERVER_URL=" + api, "--env", "WORKOS_REDIRECT_URI=https://" + c.ConsoleHost() + "/auth/callback"}},
		{"admin", c.AdminHost(), c.Images.Admin, [2]string{"3200", "3201"}, []string{"--env-file", webEnvFile(dir), "--env", "ADMIN_PAPERBOAT_SERVER_URL=" + api, "--env", "ADMIN_ORIGIN=https://" + c.AdminHost()}},
	}
	here := all[:0]
	for _, p := range all {
		if p.image != "" {
			p.env = slices.Concat(p.env, c.pageServerArgs(dir), proxyEnvironmentArgs(dir), pageSettingsArgs(dir, p.role))
			here = append(here, p)
		}
	}
	return here
}

// ConsoleHost and AdminHost are the names of the console and the admin panel (the server derives them too).
func (c ServerConfig) ConsoleHost() string { return cmp.Or(c.Console, "app."+c.PartsDomain()) }
func (c ServerConfig) AdminHost() string   { return cmp.Or(c.Admin, "admin."+c.PartsDomain()) }

// FilesHost is the name of the file storage pbh runs (likewise).
func (c ServerConfig) FilesHost() string { return cmp.Or(c.Files, "s3."+c.PartsDomain()) }

func webContainer(owner, role string, slot int) string {
	return serverContainer(owner, role+"-"+string(rune('a'+slot)))
}

// webArgs runs p in slot without rights, reachable only on loopback. Docker starts it again when it stops: it is stateless, and
// neither the server nor the other page may stop with it.
func webArgs(c ServerConfig, owner string, journald bool, p webPart, slot int) []string {
	args := []string{"run", "-d", "--name", webContainer(owner, p.role, slot), "--label", ownerLabel + "=" + owner, "--restart", "always",
		"--network", "host", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--memory", "1g", "--stop-timeout", "10"}
	args = append(args, p.env...)
	args = append(args, "--env", "HOSTNAME=127.0.0.1", "--env", "PORT="+p.ports[slot])
	return append(append(args, ContainerLogging(journald, p.role).dockerArgs()...), p.image)
}

// ConsoleKey is the key the console signs its visitors' addresses with, made once; "" when there is none yet and create is false.
func ConsoleKey(dir string, create bool) (string, error) {
	data, err := readPrivateFile(webEnvFile(dir), 4096)
	if key, ok := strings.CutPrefix(strings.TrimSpace(string(data)), ConsoleKeyName+"="); err == nil && ok && key != "" {
		return key, nil
	}
	if !create {
		return "", nil
	}
	secret := make([]byte, 32)
	_, _ = rand.Read(secret) // never fails
	key := base64.RawURLEncoding.EncodeToString(secret)
	return key, WriteConsoleKey(dir, key)
}

// WriteConsoleKey keeps the key the settings file names.
func WriteConsoleKey(dir, key string) error {
	return WritePrivateFile(webEnvFile(dir), []byte(ConsoleKeyName+"="+key+"\n"))
}

// PageSettingsFile holds what the settings file says for one page, "console" or "admin", as NAME=value lines.
func PageSettingsFile(dir, role string) string {
	return filepath.Join(dir, "server", role+"-settings.env")
}

// pageSettingsArgs gives a page its settings; the label has it start again when they change.
func pageSettingsArgs(dir, role string) []string {
	data, err := readPrivateFile(PageSettingsFile(dir, role), maxServerConfigBytes)
	if err != nil {
		return nil
	}
	sum := sha256.Sum256(data)
	return []string{"--env-file", PageSettingsFile(dir, role), "--label", "dev.paperboat.page-settings=" + hex.EncodeToString(sum[:8])}
}

// serveWeb has the pages run and the proxy send r and them their requests. The server's own CA is made by the proxy, so on the first
// start the pages start once more, now trusting it.
func (s *serverRuntime) serveWeb(ctx context.Context, r serverRoute) error {
	s.startWeb(ctx)
	if err := s.route(ctx, r, true); err != nil {
		return err
	}
	if s.c.TLS == TLSInternal && !s.c.PagesOnly && len(s.web) > 0 && !fileExists(ProxyCAFile(s.dir)) {
		if err := s.keepProxyCA(ctx); err != nil {
			return err
		}
		s.startWeb(ctx)
		if err := s.route(ctx, r, true); err != nil {
			return err
		}
	}
	return s.retireWeb(ctx)
}

// keepProxyCA waits for the proxy to make its CA and copies the certificate, which is public, to ProxyCAFile.
func (s *serverRuntime) keepProxyCA(ctx context.Context) error {
	wait, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		ca, err := ProxyCA(wait, s.dir)
		if err == nil {
			return writePublicFile(ProxyCAFile(s.dir), ca)
		}
		select {
		case <-wait.Done():
			return err
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// writePublicFile writes a file the pages' own user can read, whatever the umask: the service's is 0077.
func writePublicFile(path string, data []byte) error {
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return err
	}
	return os.Chmod(path, 0o644)
}

// startWeb has every page of this machine run with its present settings, a changed one beside the one that serves, and sets where the
// proxy finds them. A page that does not start keeps its previous container, and the server never waits for it: its name tells.
func (s *serverRuntime) startWeb(ctx context.Context) {
	s.web = map[string]string{}
	for _, p := range s.c.webParts(s.dir) {
		slot, err := s.startWebPart(ctx, p)
		if err != nil && ctx.Err() == nil {
			fmt.Fprintf(s.out, "The %s did not start: %s (pbh logs %s)\n", p.role, err, p.role)
		}
		s.web[p.role] = "127.0.0.1:" + p.ports[slot]
	}
}

func (s *serverRuntime) startWebPart(ctx context.Context, p webPart) (int, error) {
	serving, spec := -1, argsSpec(webArgs(s.c, s.owner, s.journald, p, 0))
	for slot := range p.ports {
		info, exists, err := inspectContainer(ctx, webContainer(s.owner, p.role, slot))
		if err != nil {
			return 0, err
		}
		if !exists || info.Owner != s.owner || !info.Running {
			continue
		}
		if info.Spec == spec && webAnswers(ctx, p.ports[slot]) == nil {
			return slot, nil
		}
		serving = slot
	}
	next := 0
	if serving == 0 {
		next = 1
	}
	name := webContainer(s.owner, p.role, next)
	if err := stopOwned(ctx, name, s.owner, 10); err != nil {
		return max(serving, 0), err
	}
	if _, err := docker(ctx, withLabel(webArgs(s.c, s.owner, s.journald, p, next), specLabel+"="+spec)...); err != nil {
		return max(serving, 0), errors.New("its container could not be started")
	}
	deadline, cancel := context.WithTimeout(ctx, webReadyTimeout)
	defer cancel()
	for {
		err := webAnswers(deadline, p.ports[next])
		if err == nil {
			return next, nil
		}
		select {
		case <-deadline.Done():
			if serving < 0 {
				return next, err // it is all there is, and may still come up
			}
			return serving, errors.Join(err, stopOwned(context.WithoutCancel(ctx), name, s.owner, 10))
		case <-time.After(250 * time.Millisecond):
		}
	}
}

const webReadyTimeout = time.Minute

func webAnswers(ctx context.Context, port string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return serverAnswers(ctx, "127.0.0.1:"+port, webProbe)
}

// retireWeb stops the containers the proxy does not send anybody to any more.
func (s *serverRuntime) retireWeb(ctx context.Context) error {
	ports := map[string][2]string{}
	for _, p := range s.c.webParts(s.dir) {
		ports[p.role] = p.ports
	}
	var errs []error
	for _, role := range webRoles {
		for slot := range 2 {
			if port, here := ports[role]; !here || s.web[role] != "127.0.0.1:"+port[slot] {
				errs = append(errs, stopOwned(ctx, webContainer(s.owner, role, slot), s.owner, 10))
			}
		}
	}
	return errors.Join(errs...)
}

var webRoles = []string{"console", "admin"}

func stopWeb(ctx context.Context, owner string) error {
	var errs []error
	for _, role := range webRoles {
		for slot := range 2 {
			errs = append(errs, stopOwned(ctx, webContainer(owner, role, slot), owner, 10))
		}
	}
	return errors.Join(errs...)
}

// webServing is the running container of a page, or the name of its first one.
func webServing(ctx context.Context, owner, role string) string {
	if info, exists, err := inspectContainer(ctx, webContainer(owner, role, 1)); err == nil && exists && info.Running {
		return webContainer(owner, role, 1)
	}
	return webContainer(owner, role, 0)
}

// ProbePath is what proves that the site at host works.
func (c ServerConfig) ProbePath(host string) string {
	if host == c.ConsoleHost() || host == c.AdminHost() {
		return webProbe
	}
	return "/healthz"
}

// proxyConfig is everything the proxy serves: the server, its pages and storage, and the owner's other websites.
func proxyConfig(c ServerConfig, dir string, r serverRoute, web map[string]string, sites []Site) string {
	config := caddyfile(c, r, sites...) + webSites(c, dir, web, sites...)
	for _, site := range sites {
		config += site.Text
	}
	return config
}

// webSites are the sites of the pages and the file storage in the proxy's configuration.
func webSites(c ServerConfig, dir string, web map[string]string, sites ...Site) string {
	tls := ownCertificate(c, sites)
	var out strings.Builder
	for _, p := range c.webParts(dir) {
		fmt.Fprintf(&out, "%s {\n\t%s\n\treverse_proxy %s {\n\t\tstream_close_delay 10m\n\t}\n}\n", p.host, tls, web[p.role])
	}
	if c.Storage {
		// The name is part of what a request is signed with, and Caddy keeps it. /healthz is no file: a path starts with the bucket.
		fmt.Fprintf(&out, "%s {\n\t%s\n\trespond /healthz 200\n\treverse_proxy %s\n}\n", c.FilesHost(), tls, storageS3)
	}
	if c.Tracker != "" {
		// /healthz only says that the name and its certificate work: GlitchTip has no such page, and nothing waits until it runs.
		// Until pbh made its first account, GlitchTip lets anybody sign up, whatever its settings say.
		fmt.Fprintf(&out, "%s {\n\t%s\n\trespond /healthz 200\n\t@signup path /_allauth/browser/v1/auth/signup* /_allauth/browser/v1/auth/*/signup\n\trespond @signup 403\n\trequest_body {\n\t\tmax_size 40MB\n\t}\n\treverse_proxy %s\n}\n", c.Tracker, tls, TrackerAddress)
	}
	return out.String()
}
