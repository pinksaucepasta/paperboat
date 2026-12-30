package containers

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/relay/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

func bindMount(path string, readOnly bool) string {
	fields := []string{"type=bind", "src=" + path, "dst=" + path}
	if readOnly {
		fields = append(fields, "readonly")
	}
	var out bytes.Buffer
	writer := csv.NewWriter(&out)
	writer.Write(fields)
	writer.Flush()
	return strings.TrimSuffix(out.String(), "\n")
}

// containerName uses the service name; capability remains the control-plane contract.
func containerName(owner, capability string) string {
	if capability == "tunnel" {
		capability = "edge"
	}
	return "paperboat-pbh-" + owner + "-" + capability
}

// ContainerName is the Docker container that runs one capability of the installation in dir.
func ContainerName(dir, capability string) string {
	return containerName(installationOwner(dir), capability)
}

func (l *Launcher) startContainer(ctx context.Context, capability, image string) error {
	return l.startContainerNamed(ctx, capability, image, containerName(installationOwner(l.StateDir), capability))
}

// SentryDSNFile is the optional owner-only file in the state directory that holds the Sentry DSN for the relay and edge
// containers. The containers get its path (the state directory is mounted at the same path) and the enabling switch,
// never the DSN itself: a value in `docker run -e` would show in the process list and `docker inspect`. The release
// is pbh's own version: the reporting library refuses to report without one. Without the file the containers report to the
// server they are connected to, unless reportsOffFile is there.
const SentryDSNFile = "sentry-dsn"

const maxSentryDSNBytes = 4096

var sentryReleasePattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

const sentrySwitch = "PAPERBOAT_SENTRY_ENABLED="

// sentryEnvironment returns the docker flags that turn reporting on or off. A DSN file or release that cannot be used only
// turns reporting off: the returned error says why and the caller warns; it must never keep a relay or edge from starting.
func sentryEnvironment(stateDir, release, node string) ([]string, error) {
	off := []string{"--env", sentrySwitch + "false"}
	path := filepath.Join(stateDir, SentryDSNFile)
	info, err := os.Lstat(path)
	toServer := errors.Is(err, os.ErrNotExist)
	if toServer {
		if _, err := os.Lstat(reportsOffFile(stateDir)); !errors.Is(err, os.ErrNotExist) {
			return off, nil
		}
	} else if err != nil || !info.Mode().IsRegular() || info.Size() > maxSentryDSNBytes || info.Mode().Perm()&0o077 != 0 {
		return off, errors.New("Sentry DSN file " + path + " must be a regular file of at most 4 KiB with owner-only permissions (mode 0600); fix or remove it")
	}
	if !sentryReleasePattern.MatchString(release) {
		return off, errors.New("pbh's own version is not a usable Sentry release")
	}
	env := []string{"--env", sentrySwitch + "true"}
	if !toServer {
		env = append(env, "--env", "PAPERBOAT_SENTRY_DSN_FILE="+path)
	}
	env = append(env, "--env", "PAPERBOAT_SENTRY_RELEASE="+release,
		"--env", "PAPERBOAT_SENTRY_ENVIRONMENT="+sentryEnvironmentLabel(stateDir))
	if sentryNodePattern.MatchString(node) {
		env = append(env, "--env", "PAPERBOAT_SENTRY_NODE="+node)
	}
	if name := NodeName(stateDir); name != "" {
		env = append(env, "--env", reporting.NodeNameEnv+"="+name)
	}
	return env, nil
}

var sentryNodePattern = regexp.MustCompile(`^node_[0-9a-f-]{36}$`)

// SentryEnvironmentFile is the optional file in the state directory that names the Sentry environment of the relay and
// edge (release.py writes "production" or "canary"). Absent means production.
const SentryEnvironmentFile = "sentry-environment"

const maxSentryEnvironmentBytes = 64

var sentryEnvironmentPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// sentryEnvironmentLabel reads the environment label. An unusable file only warns and falls back to production: the
// label must never turn reporting off or keep a container from starting.
func sentryEnvironmentLabel(stateDir string) string {
	const fallback = "production"
	path := filepath.Join(stateDir, SentryEnvironmentFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return fallback
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSentryEnvironmentBytes {
		fmt.Fprintln(os.Stderr, "pbh: WARNING:", path, "must be a regular file of at most", maxSentryEnvironmentBytes, "bytes; reporting as", fallback)
		return fallback
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) > maxSentryEnvironmentBytes {
		fmt.Fprintln(os.Stderr, "pbh: WARNING: cannot read", path, "; reporting as", fallback)
		return fallback
	}
	label := strings.TrimSpace(string(data))
	if !sentryEnvironmentPattern.MatchString(label) {
		fmt.Fprintln(os.Stderr, "pbh: WARNING:", path, "does not hold a lowercase environment name; reporting as", fallback)
		return fallback
	}
	return label
}

// capabilityNodeID is the registered node id of one capability's container, from the runtime arguments the claim
// generated (the same source the readiness check uses). Empty when it cannot be found: the container then reports
// without a node tag.
func capabilityNodeID(stateDir, capability string) string {
	args, _, err := selfhost.RuntimeArgs([]string{"run", "--state-dir", filepath.Join(stateDir, capability)})
	if err != nil {
		return ""
	}
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-node-id" {
			return args[i+1]
		}
	}
	return ""
}

// reportingRequirement returns the docker flag that makes a global node's relay or edge say it is not ready
// (reporting_unconfigured) when it cannot report to the DSN it was given. It changes only the container's own /readyz and
// /metrics, never its heartbeat, so a bad DSN cannot take a serving node away. PAPERBOAT_REPORTING_REQUIRED in the settings
// file decides otherwise: 1 also without a DSN, 0 never.
func reportingRequirement(stateDir string) []string {
	if os.Getenv(reporting.RequiredEnv) != "" {
		if !reporting.Required() {
			return nil
		}
	} else if _, err := os.Lstat(filepath.Join(stateDir, SentryDSNFile)); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if !selfhost.ClaimedGlobal(stateDir) {
		return nil
	}
	return []string{"--env", reporting.RequiredEnv + "=1"}
}

func (l *Launcher) startContainerNamed(ctx context.Context, capability, image, name string) error {
	args, warnings, err := l.runArgs(ctx, capability, image, name)
	if err != nil {
		return err
	}
	for _, warning := range warnings {
		fmt.Fprintln(os.Stderr, warning)
	}
	spec, err := l.runtimeSpec(ctx, capability, image)
	if err != nil {
		return err
	}
	if _, err := docker(ctx, withLabel(args, specLabel+"="+spec)...); err != nil {
		return errors.New("start runtime container failed; installation state retained")
	}
	return nil
}

// runtimeSpec is the digest (specLabel) of what capability's container starts with: its docker run arguments, the
// name aside (a handover starts it as <name>-next), and the runtime arguments it reads from its state directory at
// start (runtime.args and the edge's deployment.json, which pbh serve re-exports from the claim). A running container is adopted only when it carries
// the same digest, as the server's containers are (serverRuntime.spec): on 12-17 pbh update re-exported the relay's
// -tunnel-listen but kept the relay running without it, since only its image was compared.
func (l *Launcher) runtimeSpec(ctx context.Context, capability, image string) (string, error) {
	args, _, err := l.runArgs(ctx, capability, image, "")
	if err != nil {
		return "", err
	}
	for _, file := range []string{"runtime.args", "deployment.json"} { // what pbh serve exports from the claim
		b, err := os.ReadFile(filepath.Join(l.StateDir, capability, file))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", errors.New("read the generated " + file + " failed")
		}
		args = append(args, file, string(b))
	}
	if slices.Contains(args, sentrySwitch+"true") { // the arguments name only its path
		dsn, _ := os.ReadFile(filepath.Join(l.StateDir, SentryDSNFile)) // reporting never keeps a relay or edge from starting
		args = append(args, string(dsn))
	}
	return argsSpec(args), nil
}

// localServer are the docker flags of a node on the machine of its own server: the node reaches the server's name on this
// machine, whatever DNS says, and the edge hands the names of the installation to the proxy beside it. With pages alone there is
// only the proxy.
func localServer(stateDir, capability string) ([]string, error) {
	c, err := LoadProxyConfig(stateDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	args := besideServer()
	if !c.PagesOnly {
		args = append([]string{"--add-host", c.APIHost() + ":127.0.0.1"}, args...)
	}
	if capability == "tunnel" {
		names := c.Hosts()
		sites, _ := AcceptedSites(stateDir) // the server's service says when they cannot be read; the edge runs without them
		for _, site := range sites {
			names = append(names, site.Hosts...)
		}
		args = append(args, "--env", edgeports.LocalHTTPSEnv+"="+localHTTPS+" "+strings.Join(names, " "))
	}
	return args, nil
}

// runArgs is the docker run command of capability's container named name, and the warnings to show when it starts.
func (l *Launcher) runArgs(ctx context.Context, capability, image, name string) ([]string, []string, error) {
	var warnings []string
	owner := installationOwner(l.StateDir)
	args := []string{"run", "-d", "--name", name, "--label", ownerLabel + "=" + owner, "--network", "host", "--user", "0:0", "--cap-drop", "ALL", "--cap-add", "NET_BIND_SERVICE", "--security-opt", "no-new-privileges", "--read-only", "--tmpfs", "/tmp:rw,nosuid,nodev,size=16m", "--mount", bindMount(l.StateDir, false)}
	sentry, warning := sentryEnvironment(l.StateDir, l.Release, capabilityNodeID(l.StateDir, capability))
	if warning != nil {
		warnings = append(warnings, fmt.Sprint("pbh: error reporting is off for the ", capability, " container: ", warning))
	}
	if capability == "tunnel" { // the edge binds one listener per raw TCP tunnel fleet-wide: it needs the file limit
		args = append(args, "--ulimit", "nofile=1048576:1048576")
		// Every docker stop (pbh stop, pbh restart edge, a Docker restart) lets the edge drain its open streams.
		args = append(args, "--stop-timeout", strconv.Itoa(int(DrainTimeout/time.Second)))
	}
	local, err := localServer(l.StateDir, capability)
	if err != nil {
		return nil, nil, err
	}
	args = append(append(append(args, local...), proxyEnvironmentArgs(l.StateDir)...), sentry...)
	args = append(args, ContainerLogging(journaldAvailable(ctx), capability).dockerArgs()...)
	required := reportingRequirement(l.StateDir)
	if len(required) != 0 && slices.Contains(sentry, sentrySwitch+"false") {
		warnings = append(warnings, fmt.Sprint("pbh: ERROR: this managed node requires error reporting, but pbh passes the ", capability, " container no DSN (", filepath.Join(l.StateDir, SentryDSNFile), "); it reports not ready: ", reporting.UnconfiguredReason))
	}
	args = append(args, required...)
	seen := map[string]bool{}
	for _, path := range l.ReadOnlyFiles {
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		if !filepath.IsAbs(path) {
			return nil, nil, errors.New("runtime trust file must have an absolute path")
		}
		relative, err := filepath.Rel(l.StateDir, path)
		if err != nil {
			return nil, nil, err
		}
		if relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			continue
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
			return nil, nil, errors.New("runtime trust file must be a bounded regular file")
		}
		args = append(args, "--mount", bindMount(path, true))
	}
	args = append(args, image, "run", "--state-dir", filepath.Join(l.StateDir, capability))
	return args, warnings, nil
}

// RemoveRenamedRuntime removes the former capability-named container after the
// new service is ready and the previous supervisor has stopped.
func RemoveRenamedRuntime(ctx context.Context, dir string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("installation directory must be absolute")
	}
	owner := installationOwner(dir)
	return removeOwned(ctx, "paperboat-pbh-"+owner+"-tunnel", owner)
}
