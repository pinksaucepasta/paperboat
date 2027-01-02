package main

import (
	"cmp"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// takeNames gives c the names of the parts as the file gives them; the server reads the same settings.
func takeNames(c *containers.ServerConfig, file *settings.File) {
	console, _, _ := strings.Cut(file.Get(installation.ConsoleOrigin), ",")
	c.Domain = file.Get(installation.BaseDomain)
	c.API, c.Console, c.Admin = originHost(file.Get(installation.APIAddress)), originHost(console), originHost(file.Get(installation.AdminOrigin))
	c.Files = strings.TrimSpace(file.Get(installation.StorageHost))
}

func originHost(origin string) string {
	origin = strings.TrimSpace(origin)
	if u, err := url.Parse(origin); err == nil && u.Scheme == "https" && u.Host != "" && origin == "https://"+u.Host {
		return u.Host
	}
	return origin // ServerConfig.Validate refuses it
}

// partsDomain is the domain of the names the file does not give.
func partsDomain(file *settings.File) string {
	var c containers.ServerConfig
	takeNames(&c, file)
	return c.PartsDomain()
}

// checkPartNames refuses names of parts that cannot be, wherever the parts run; tracker is the error tracker's.
func checkPartNames(file *settings.File, tracker string) error {
	c := containers.ServerConfig{Tracker: tracker}
	takeNames(&c, file)
	if containers.ValidDomain(c.Domain) { // a missing or wrong one has its own message
		if err := c.ValidateNames(); err != nil {
			return err
		}
	}
	domain := c.PartsDomain()
	return installation.CheckNames(c.Domain, c.PartNames(), map[string]string{
		installation.TunnelDomain:      cmp.Or(strings.TrimSpace(file.Get(installation.TunnelDomain)), "tunnel."+c.Domain),
		installation.RuntimeDomain:     cmp.Or(strings.TrimSpace(file.Get(installation.RuntimeDomain)), "runtime."+domain),
		installation.LocalAccessDomain: cmp.Or(strings.TrimSpace(file.Get(installation.LocalAccessDomain)), "local."+domain),
	})
}

// followNames has pbh apply take over the names that the certificate of a machine without the server is for, when the settings of the
// server's machine gave its parts others. A machine that is getting or giving away a part has another number of names, or Taking. It
// applies only when the server hands out those names: the certificate can be here long before, and each apply restarts the service.
func followNames(ctx context.Context, dir string) error {
	c, err := containers.LoadProxyConfig(dir)
	if err != nil || !c.PagesOnly {
		return err
	}
	m, err := containers.LoadMachine(dir)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(containers.ProxyCertificateDir(dir), containers.ProxyCertificateFile))
	if err != nil {
		return err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return errors.New("the certificate is damaged")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return err
	}
	now, names := c.Hosts(), leaf.DNSNames
	slices.Sort(now)
	slices.Sort(names)
	if len(m.Taking) > 0 || len(now) != len(names) || slices.Equal(now, names) {
		return nil
	}
	from, tracker, err := m.PageSettings(ctx, dir)
	if err != nil {
		return fmt.Errorf("ask the server for this machine's names: %w", err)
	}
	if from[installation.BaseDomain] == "" {
		return nil // a server without a settings file names none: apply would change nothing
	}
	none, err := settings.Parse("")
	if err != nil {
		return err
	}
	file, err := pagesFile(none, from)
	if err != nil {
		return err
	}
	api := c.API
	takeNames(&c, file)
	c.API = api
	if tracker != nil && c.Tracker != "" {
		c.Tracker = tracker.Host
	}
	given := c.Hosts()
	slices.Sort(given)
	if !slices.Equal(given, names) {
		return fmt.Errorf("the server's machine does not say yet that this machine's names are %s", strings.Join(names, " and "))
	}
	if err := applyApart(ctx, "apply", "--unattended"); err != nil {
		return err
	}
	return fmt.Errorf("pbh apply changes this machine's names to %s", strings.Join(names, " and ")) // asked again until it did
}

// applyApart is replaced by tests (it starts a system service).
var applyApart = runApart

// pageSettingNames is what each page reads and the setting it comes from.
var pageSettingNames = []struct{ page, name, setting string }{
	{"console", "WORKOS_CLIENT_ID", "PAPERBOAT_WORKOS_CLIENT_ID"},
	{"admin", "STATUS_API_URL", installation.StatusAdminURL},
	{"admin", "STATUS_ADMIN_TOKEN", installation.StatusAdminToken},
	{"admin", "PAPERBOAT_STRIPE_DASHBOARD_URL", installation.StripeDashboard},
	{"", "PAPERBOAT_SITE_URL", "PAPERBOAT_MAIL_SITE_URL"},
	{"console", "PAPERBOAT_SENTRY_DSN", installation.ConsoleSentryDSN},
	{"admin", "PAPERBOAT_SENTRY_DSN", installation.AdminSentryDSN},
}

// pagesFile is what the pages of a machine without the server read: the server's settings and, from this machine's own file, the one
// secret among them, which the server does not hand out.
func pagesFile(own *settings.File, server map[string]string) (*settings.File, error) {
	file, err := settings.Parse("")
	if err != nil {
		return nil, err
	}
	token, err := own.Value(installation.StatusAdminToken)
	if err != nil {
		return nil, err
	}
	for name, value := range server {
		err = errors.Join(err, file.Set(name, value))
	}
	return file, errors.Join(err, file.Set(installation.StatusAdminToken, token))
}

// pageSettings are the settings of the console and the admin panel, as NAME=value lines.
func pageSettings(file *settings.File, trackers map[string]string) (map[string][]byte, error) {
	every := ""
	if file.Get(installation.StripeDashboard) == "" { // only our own cloud sells; the pages of any other server look different
		every = "PAPERBOAT_SELF_HOSTED=true\n"
	}
	if defaultDocsURL != "" {
		every += "PAPERBOAT_DOCS_URL=" + defaultDocsURL + "\n"
	}
	pages := map[string][]byte{"console": []byte(every), "admin": []byte(every)}
	for _, s := range pageSettingNames {
		value, err := file.Value(s.setting)
		if err != nil {
			return nil, err
		}
		if value == "" {
			value = trackers[s.setting]
		}
		if value == "" {
			continue
		}
		if strings.ContainsAny(value, "\r\n\x00") {
			return nil, commandError(s.setting + " must be one line")
		}
		for page := range pages {
			if s.page == "" || s.page == page {
				pages[page] = append(pages[page], s.name+"="+value+"\n"...)
			}
		}
	}
	return pages, nil
}

// shownPageTrackers hands them to a page on another machine.
func shownPageTrackers(trackers map[string]string) []installation.ShownSetting {
	var shown []installation.ShownSetting
	for _, name := range []string{installation.ConsoleSentryDSN, installation.AdminSentryDSN} {
		if trackers[name] != "" {
			shown = append(shown, installation.ShownSetting{Name: name, Value: trackers[name]})
		}
	}
	return shown
}
