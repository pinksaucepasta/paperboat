package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// shellKept is all pbh and the programs it starts take from the shell or systemd: where programs are, the home folder, the
// language and the terminal. Every setting comes from the settings file.
var shellKept = []string{"PATH", "HOME", "LANG", "LC_ALL", "LC_CTYPE", "TERM", "COLORTERM", "NO_COLOR"}

// ownEnvironment is the environment of this process and so of every program it starts: shellKept, then what the file says about
// proxies and the error tracker, under the names the code pbh shares with other programs reads.
func ownEnvironment(shell func(string) string, file *settings.File) []string {
	var env []string
	for _, name := range shellKept {
		if value := shell(name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	if file == nil {
		return env
	}
	env = append(env, containers.ProxyEnvironment(file.Get)...)
	tracked := false
	for _, s := range file.All() {
		if errorTracker(s.Name) {
			env = append(env, s.Name+"="+s.Value)
			tracked = tracked || strings.HasPrefix(s.Name, sentryDSN)
		}
	}
	if tracked {
		env = append(env, "PAPERBOAT_SENTRY_ENABLED=true")
		if file.Get("PAPERBOAT_SENTRY_RELEASE") == "" {
			env = append(env, "PAPERBOAT_SENTRY_RELEASE="+version)
		}
	}
	return env
}

const sentryDSN = "PAPERBOAT_SENTRY_DSN"

// trackerSettings are about error reports: pbh reads those too, on every machine.
var trackerSettings = []string{sentryDSN, sentryDSN + "_FILE", "PAPERBOAT_SENTRY_RELEASE", "PAPERBOAT_SENTRY_ENVIRONMENT", "PAPERBOAT_SENTRY_LOGS_ENABLED",
	"PAPERBOAT_SENTRY_METRICS_ENABLED", "PAPERBOAT_SENTRY_TRACES_SAMPLE_RATE", reporting.RequiredEnv}

func errorTracker(name string) bool { return slices.Contains(trackerSettings, name) }

// shellProxy is the web proxy of the shell pbh was started from: the questions offer it, nothing else uses it.
var shellProxy string

// useOwnEnvironment replaces the environment, before anything reads it.
func useOwnEnvironment() {
	file, err := settings.Load(settingsPath)
	if err != nil {
		file = nil // none, not readable for this user, or with a mistake that pbh apply names
	}
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if value := os.Getenv(name); shellProxy == "" && containers.ValidProxy(value) {
			shellProxy = value
		}
	}
	env := ownEnvironment(os.Getenv, file)
	os.Clearenv()
	for _, line := range env {
		name, value, _ := strings.Cut(line, "=")
		_ = os.Setenv(name, value)
	}
}

// lineProxy is the proxy of an install line, "" without one. The installer hands it over in a file: it may hold a password, and
// everybody on the machine can read a command line.
func lineProxy(fs *flag.FlagSet) (string, error) {
	path := fs.Lookup("proxy-file").Value.String()
	if path == "" {
		return "", nil
	}
	data, err := settings.ReadBounded(path)
	if err != nil {
		return "", withMessage("read the proxy failed; run the install line again", err)
	}
	proxy := strings.TrimSpace(string(data))
	if !containers.ValidProxy(proxy) {
		return "", usage("the web proxy must look like http://HOST:PORT")
	}
	return proxy, useProxy(proxy)
}

// useProxy has this pbh use proxy from now on.
func useProxy(proxy string) error {
	for _, line := range containers.ProxyEnvironment(func(name string) string {
		if name == installation.HTTPProxy || name == installation.HTTPSProxy {
			return proxy
		}
		return ""
	}) {
		name, value, _ := strings.Cut(line, "=")
		if err := os.Setenv(name, value); err != nil {
			return err
		}
	}
	return nil
}

// keepProxy writes the proxy of an install line into the settings file, unless that names one.
func keepProxy(proxy string, out io.Writer) error {
	if proxy == "" {
		return nil
	}
	file, err := settings.Load(settingsPath)
	if errors.Is(err, os.ErrNotExist) {
		file, err = settings.Parse("# This machine's part of Paperboat. After a change run: sudo pbh apply\n")
	}
	if err != nil {
		return commandError(err.Error())
	}
	if file.Get(installation.HTTPProxy)+file.Get(installation.HTTPSProxy) != "" {
		return nil
	}
	if err := errors.Join(file.Set(installation.HTTPProxy, proxy), file.Set(installation.HTTPSProxy, proxy), file.Save(settingsPath)); err != nil {
		return withMessage("the proxy could not be written to "+settingsPath, err)
	}
	fmt.Fprintf(out, "Paperboat uses the web proxy of this shell. It stands in %s.\n", settingsPath)
	return nil
}

// checkProxy refuses a proxy nobody can use, and says when Docker needs it too: it downloads the images with a setting of its own.
func checkProxy(ctx context.Context, file *settings.File, out io.Writer) error {
	named := false
	for _, name := range []string{installation.HTTPProxy, installation.HTTPSProxy} {
		if v := strings.TrimSpace(file.Get(name)); v != "" {
			if named = true; !containers.ValidProxy(v) {
				return commandError(settingsPath + ": " + name + " must look like http://HOST:PORT")
			}
		}
	}
	if !named {
		return nil
	}
	bounded, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if used, err := containers.DockerUsesProxy(bounded); err == nil && !used {
		fmt.Fprintf(out, "Docker does not use your web proxy, so it may not download the images. Write this into /etc/docker/daemon.json with the values of %s, then run: sudo systemctl restart docker\n"+
			"  {\"proxies\": {\"http-proxy\": \"…\", \"https-proxy\": \"…\"}}\n", settingsPath)
	}
	return nil
}

// withSettings gives the containers what the file says for all of them, the proxy and the error tracker for the node, and runs
// apply. Then the service starts again if that changed; an apply that fails leaves what was there.
func withSettings(ctx context.Context, dir string, file *settings.File, apply func() error) error {
	dsn, err := file.Value(sentryDSN)
	if err != nil {
		return commandError(settingsPath + ": " + err.Error())
	}
	proxies, err := containers.WriteProxyEnvironment(dir, containers.ProxyEnvironment(file.Get))
	if err != nil {
		return err
	}
	tracker, err := containers.WriteSentryDSN(dir, dsn)
	if err == nil {
		err = apply()
	}
	if err != nil {
		for _, undo := range []func() error{proxies, tracker} {
			if undo == nil {
				continue
			}
			if failed := undo(); failed != nil {
				err = errors.Join(err, failed)
			}
		}
		return err
	}
	if proxies == nil && tracker == nil {
		return nil
	}
	return restartService(ctx)
}

// restartService has the service and its containers start again with new settings; what did not change keeps running.
func restartService(ctx context.Context) error {
	if _, err := systemctlCommand(ctx, "is-active", "--quiet", "paperboat-selfhost.service"); err != nil {
		return nil // it is not running: it starts with them
	}
	if _, err := systemctlCommand(ctx, "restart", "paperboat-selfhost.service"); err != nil {
		return withMessage("the service did not start again with the new settings; run pbh status", err)
	}
	return nil
}
