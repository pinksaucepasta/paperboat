package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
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

// noTelemetry (--no-telemetry on any command) is PAPERBOAT_TELEMETRY=off before there is a settings file.
var noTelemetry bool

// reportSwitch decides where pbh's own errors go when the settings file (nil with unread: why) names no error tracker: to the
// one this node was installed with, else to Paperboat's, which release builds carry (reporting.DefaultDSN). Off is anything the
// owner wrote but on, and not knowing what they wrote.
func reportSwitch(file *settings.File, unread error, state string) []string {
	if file != nil && file.Get(sentryDSN)+file.Get(sentryDSN+"_FILE") != "" {
		return nil
	}
	own := filepath.Join(state, containers.SentryDSNFile)
	opened, err := os.Open(own)
	if err == nil {
		opened.Close()
		return []string{"PAPERBOAT_SENTRY_ENABLED=true", sentryDSN + "_FILE=" + own, "PAPERBOAT_SENTRY_RELEASE=" + version}
	}
	off := noTelemetry || !errors.Is(err, os.ErrNotExist)
	if file == nil {
		off = off || !errors.Is(unread, os.ErrNotExist)
	} else {
		off = off || telemetryOff(file)
	}
	if off {
		return []string{"PAPERBOAT_SENTRY_ENABLED=false"}
	}
	return nil
}

// telemetryOff is whether the owner switched reports off: pbh's to Paperboat, and the relay's and edge's to their server.
func telemetryOff(file *settings.File) bool {
	return !slices.Contains([]string{"", "on", "1", "true"}, strings.ToLower(strings.TrimSpace(file.Get(installation.Telemetry))))
}

// reportsToPaperboat is whether pbh's errors go to Paperboat; a setup says so.
func reportsToPaperboat() bool {
	return reporting.DefaultDSN != "" && os.Getenv(sentryDSN)+os.Getenv(sentryDSN+"_FILE") == "" && os.Getenv("PAPERBOAT_SENTRY_ENABLED") != "false"
}

const installationFile = "installation-number"

// reportName is how this machine's events are told apart: by its node's name in the owner's own tracker, and by a random number
// in Paperboat's. The number is made once and kept in state; before that directory is there it is the one of this run.
func reportName(state string) string {
	if !reportsToPaperboat() {
		return containers.NodeName(state)
	}
	path := filepath.Join(state, installationFile)
	if data, err := settings.ReadBounded(path); err == nil && reporting.ValidInstallation(strings.TrimSpace(string(data))) {
		return strings.TrimSpace(string(data))
	}
	number := reporting.NewInstallation()
	if info, err := os.Stat(state); err == nil && info.IsDir() {
		_ = containers.WritePrivateFile(path, []byte(number+"\n")) // without it the next run has another number
	}
	return number
}

// keepNoTelemetry writes --no-telemetry into file, which is about to be saved.
func keepNoTelemetry(file *settings.File) error {
	if !noTelemetry {
		return nil
	}
	return file.Set(installation.Telemetry, "off")
}

// shellProxy is the internet proxy of the shell pbh was started from: setup and restore take it over, nothing else uses it.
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
	noTelemetry = argNoTelemetry(os.Args[1:])
	env := append(ownEnvironment(os.Getenv, file), reportSwitch(file, err, defaultState)...)
	os.Clearenv()
	for _, line := range env {
		name, value, _ := strings.Cut(line, "=")
		_ = os.Setenv(name, value)
	}
}

// argNoTelemetry reports whether the command line turns telemetry off, in
// any spelling the flag parser accepts (--no-telemetry, -no-telemetry, with
// =true; =false does not), before a "--".
func argNoTelemetry(args []string) bool {
	off := false
	for _, arg := range args {
		if arg == "--" {
			break
		}
		name, value, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "--"), "-"), "=")
		if name != "no-telemetry" {
			continue
		}
		off = value != "false"
	}
	return off
}

// lineProxy is the proxy of an install line, "" without one. The installer hands it over in a file: it may hold a password, and
// everybody on the machine can read a command line.
func lineProxy(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	data, err := settings.ReadBounded(path)
	if err != nil {
		return "", withMessage("could not read the proxy settings; run the install command again", err)
	}
	proxy := strings.TrimSpace(string(data))
	if !containers.ValidProxy(proxy) {
		return "", usage("the internet proxy must look like http://HOST:PORT")
	}
	return proxy, useProxy(proxy)
}

// useProxy has this pbh use proxy from now on, "" none.
func useProxy(proxy string) error {
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if err := os.Unsetenv(name); err != nil {
			return err
		}
	}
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

// keepLine writes what an install line says about this machine into the settings file: --no-telemetry, and its proxy unless the
// file names one.
func keepLine(proxy string, out io.Writer) error {
	if proxy == "" && !noTelemetry {
		return nil
	}
	file, err := settings.Load(settingsPath)
	if errors.Is(err, os.ErrNotExist) {
		file, err = settings.Parse("# This machine's part of Paperboat. After a change run: pbh apply\n")
	}
	if err != nil {
		return commandError(err.Error())
	}
	err = keepNoTelemetry(file)
	keepProxy := proxy != "" && file.Get(installation.HTTPProxy)+file.Get(installation.HTTPSProxy) == ""
	if keepProxy {
		err = errors.Join(err, file.Set(installation.HTTPProxy, proxy), file.Set(installation.HTTPSProxy, proxy))
	}
	if err = errors.Join(err, file.Save(settingsPath)); err != nil {
		return withMessage("the install command's settings could not be written to "+settingsPath, err)
	}
	if !keepProxy {
		return nil
	}
	fmt.Fprintf(out, "Internet proxy saved in %s\n", settingsPath)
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
		fmt.Fprintf(out, "Docker does not use your internet proxy, so it may not download the images. Add this to /etc/docker/daemon.json (keep what is there) with the values of %s, then run: sudo systemctl restart docker\n"+
			"  {\"proxies\": {\"http-proxy\": \"<http proxy>\", \"https-proxy\": \"<https proxy>\"}}\n", settingsPath)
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
	off, offErr := containers.WriteReportsOff(dir, telemetryOff(file))
	if err = errors.Join(err, offErr); err == nil {
		err = apply()
	}
	if err != nil && !errors.As(err, new(servedError)) { // what serves was started with them
		for _, undo := range []func() error{proxies, tracker, off} {
			if undo == nil {
				continue
			}
			if failed := undo(); failed != nil {
				err = errors.Join(err, failed)
			}
		}
	}
	if err != nil {
		return err
	}
	if proxies == nil && tracker == nil && off == nil {
		return nil
	}
	if _, err := systemctlCommand(ctx, "systemctl", "is-active", "--quiet", "paperboat-selfhost.service"); err != nil {
		return nil // it is not running: it starts with them
	}
	if err := restartService(ctx, dir); err != nil {
		return withMessage("the service did not start again with the new settings; run pbh status", err)
	}
	return nil
}
