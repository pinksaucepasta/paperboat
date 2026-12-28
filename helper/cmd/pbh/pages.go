package main

import (
	"errors"
	"net/url"
	"strings"

	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// consoleHost is the console's name when the file gives it one of its own (the server reads the same setting), "" otherwise.
func consoleHost(file *settings.File) string {
	first, _, _ := strings.Cut(file.Get("PAPERBOAT_BROWSER_LOGIN_ORIGIN"), ",")
	if first = strings.TrimSpace(first); first == "" {
		return ""
	}
	if u, err := url.Parse(first); err == nil && u.Scheme == "https" && u.Host != "" && first == "https://"+u.Host {
		return u.Host
	}
	return first // ServerConfig.Validate refuses it
}

// pageSettingNames is what each page reads and the setting it comes from.
var pageSettingNames = []struct{ page, name, setting string }{
	{"console", "WORKOS_CLIENT_ID", "PAPERBOAT_WORKOS_CLIENT_ID"},
	{"admin", "STATUS_API_URL", installation.StatusURL},
	{"admin", "STATUS_ADMIN_TOKEN", installation.StatusAdminToken},
	{"admin", "PAPERBOAT_STRIPE_DASHBOARD_URL", installation.StripeDashboard},
	{"", "PAPERBOAT_SITE_URL", "PAPERBOAT_MAIL_SITE_URL"},
	{"", "PAPERBOAT_POSTHOG_KEY", "PAPERBOAT_POSTHOG_CAPTURE_KEY"},
	{"", "PAPERBOAT_POSTHOG_HOST", "PAPERBOAT_POSTHOG_CAPTURE_HOST"},
	{"", "PAPERBOAT_SENTRY_DSN", installation.PagesSentryDSN},
	{"", "PAPERBOAT_DOCS_URL", installation.DocsURL},
	{"", "PAPERBOAT_SUPPORT_EMAIL", installation.SupportEmail},
	{"", "PAPERBOAT_STATUS_URL", installation.StatusURL},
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
func pageSettings(file *settings.File) (map[string][]byte, error) {
	pages := map[string][]byte{"console": {}, "admin": {}}
	if file.Get(installation.StripeDashboard) == "" { // only our own cloud sells; the pages of any other server look different
		for page := range pages {
			pages[page] = []byte("PAPERBOAT_SELF_HOSTED=true\n")
		}
	}
	for _, s := range pageSettingNames {
		value, err := file.Value(s.setting)
		if err != nil {
			return nil, err
		}
		if value == "" && s.setting == installation.DocsURL {
			value = defaultDocsURL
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
