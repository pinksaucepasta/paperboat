package containers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// ValidProxy takes http://HOST:PORT or https://HOST:PORT, with a user and a password when the proxy wants them.
func ValidProxy(value string) bool {
	u, err := url.Parse(value)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && strings.Trim(u.Path, "/") == "" &&
		u.RawQuery == "" && u.Fragment == "" && !strings.ContainsAny(value, " \t\r\n")
}

// ProxyEnvironment is the web proxy the settings name, as every program reads it, in both spellings because programs differ; nil
// without one. This machine and the installation's own names are never asked through it.
func ProxyEnvironment(get func(string) string) []string {
	plain, secure := strings.TrimSpace(get(installation.HTTPProxy)), strings.TrimSpace(get(installation.HTTPSProxy))
	if plain == "" && secure == "" {
		return nil
	}
	direct := "localhost,127.0.0.1,::1"
	domain := strings.TrimSpace(get(installation.BaseDomain))
	if domain != "" {
		direct += ",." + domain
	}
	if beside := installation.PartsDomain(strings.TrimPrefix(strings.TrimSpace(get(installation.APIAddress)), "https://"), ""); beside != "" && beside != domain {
		direct += ",." + beside
	}
	for _, setting := range []string{installation.APIAddress, installation.ConsoleOrigin, installation.AdminOrigin, installation.StorageHost, installation.TrackerHost} {
		for _, address := range strings.Split(get(setting), ",") {
			if host := strings.TrimPrefix(strings.TrimSpace(address), "https://"); host != "" {
				direct += "," + host
			}
		}
	}
	if more := strings.TrimSpace(get(installation.NoProxy)); more != "" {
		direct += "," + more
	}
	env := []string{"NODE_USE_ENV_PROXY=1"} // Node.js asks to be told
	for _, v := range [][2]string{{"HTTP_PROXY", plain}, {"HTTPS_PROXY", secure}, {"NO_PROXY", direct}} {
		if v[1] != "" {
			env = append(env, v[0]+"="+v[1], strings.ToLower(v[0])+"="+v[1])
		}
	}
	return env
}

func proxyEnvironmentFile(dir string) string { return filepath.Join(dir, "proxy.env") }

// WriteProxyEnvironment keeps env for the containers, owner-only: a proxy's address may hold a password.
func WriteProxyEnvironment(dir string, env []string) (undo func() error, err error) {
	content := ""
	if len(env) > 0 {
		content = strings.Join(env, "\n") + "\n"
	}
	return keepPrivate(proxyEnvironmentFile(dir), content)
}

// WriteSentryDSN keeps the error tracker's address for the relay and the edge; "" is none.
func WriteSentryDSN(dir, dsn string) (undo func() error, err error) {
	if dsn = strings.TrimSpace(dsn); dsn != "" {
		dsn += "\n"
	}
	return keepPrivate(filepath.Join(dir, SentryDSNFile), dsn)
}

// reportsOffFile is there when the owner switched the reports of the relay and the edge off.
func reportsOffFile(dir string) string { return filepath.Join(dir, "reports-off") }

// WriteReportsOff keeps whether the relay and the edge report nothing. A tracker of the node's own (SentryDSNFile) wins over it.
func WriteReportsOff(dir string, off bool) (undo func() error, err error) {
	content := ""
	if off {
		content = "off\n"
	}
	return keepPrivate(reportsOffFile(dir), content)
}

// keepPrivate makes path hold content, or takes it away for "". undo puts back what was there; nil when nothing changed.
func keepPrivate(path, content string) (undo func() error, err error) {
	before, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if bytes.Equal(before, []byte(content)) {
		return nil, nil
	}
	undo = func() error {
		_, err := keepPrivate(path, string(before))
		return err
	}
	if content == "" {
		return undo, os.Remove(path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return undo, WritePrivateFile(path, []byte(content))
}

// proxyEnvironmentArgs are the docker flags that give a container the proxy. The label changes with it, so that a container with
// another one is not kept (argsSpec).
func proxyEnvironmentArgs(dir string) []string {
	data, err := os.ReadFile(proxyEnvironmentFile(dir))
	if err != nil {
		return nil
	}
	sum := sha256.Sum256(data)
	return []string{"--env-file", proxyEnvironmentFile(dir), "--label", "dev.paperboat.outgoing-proxy=" + hex.EncodeToString(sum[:8])}
}

// DockerUsesProxy reports whether Docker downloads images through a proxy: it has its own setting.
func DockerUsesProxy(ctx context.Context) (bool, error) {
	out, err := docker(ctx, "info", "--format", "{{.HTTPProxy}}{{.HTTPSProxy}}")
	return strings.TrimSpace(string(out)) != "", err
}
