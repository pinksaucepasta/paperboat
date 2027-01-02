package main

import (
	"cmp"
	"errors"
	"net/url"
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

// checkNames refuses names of parts that cannot be, wherever the parts run; tracker is the error tracker's.
func checkNames(file *settings.File, tracker string) error {
	c := containers.ServerConfig{Tracker: tracker}
	takeNames(&c, file)
	if containers.ValidDomain(c.Domain) { // a missing or wrong one has its own message
		if err := c.ValidateNames(); err != nil {
			return err
		}
	}
	domain := c.PartsDomain()
	return installation.CheckNames(c.PartNames(), map[string]string{
		installation.TunnelDomain:      cmp.Or(strings.TrimSpace(file.Get(installation.TunnelDomain)), "tunnel."+c.Domain),
		installation.RuntimeDomain:     cmp.Or(strings.TrimSpace(file.Get(installation.RuntimeDomain)), "runtime."+domain),
		installation.LocalAccessDomain: cmp.Or(strings.TrimSpace(file.Get(installation.LocalAccessDomain)), "local."+domain),
	})
}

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
