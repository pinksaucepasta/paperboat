package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

// serverInstall is one run of `pbh install --server`: the configuration it applies and what it replaces.
type serverInstall struct {
	dir      string
	config   containers.ServerConfig
	previous containers.ServerConfig
	existing bool
	secrets  map[string]string
}

// Install waits this long for the service to report the new server ready (a first migration, image start), and
// then for public HTTPS (a first certificate from Let's Encrypt).
const (
	serverInstallTimeout = 10 * time.Minute
	serverHTTPSTimeout   = 5 * time.Minute
)

// serverProbe is how install reaches the server through its public name; tests replace it.
var serverProbe = func(ctx context.Context, url string) error {
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", response.StatusCode)
	}
	return nil
}

func applyServerInstall(ctx context.Context, in serverInstall, noService bool, out io.Writer) (err error) {
	c := &in.config
	if err := c.Validate(); err != nil {
		return usage(err.Error())
	}
	if err := checkServerSecrets(in.dir, *c, in.secrets); err != nil {
		return err
	}
	if noService {
		if err := writeServerSecrets(in.dir, in.secrets); err != nil {
			return err
		}
		return containers.SaveServerConfig(in.dir, *c)
	}
	if err := ensureServerImages(ctx, *c, out); err != nil {
		return err
	}
	// Before the containers start, so they log to the journal it sizes (as install does for a relay or edge).
	if _, err := containers.SetupJournal(ctx, out); err != nil {
		return commandError("the log size setting is invalid: " + err.Error() + "; fix it and rerun pbh install")
	}
	if !in.existing {
		if err := checkServerHost(*c); err != nil {
			return err
		}
	}
	snapshot, err := snapshotServerFiles(in.dir, in.secrets)
	if err != nil {
		return err
	}
	started := time.Now()
	defer func() {
		if err == nil {
			return
		}
		// A first install that never served leaves nothing; a failed upgrade puts the previous files back.
		recovery, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		err = errors.Join(err, rollbackServerInstall(recovery, in, snapshot, out))
	}()
	if err := writeServerSecrets(in.dir, in.secrets); err != nil {
		return err
	}
	if err := containers.SaveServerConfig(in.dir, *c); err != nil {
		return err
	}
	// The release workflow publishes into it; until a release does, the server serves no release metadata.
	if err := os.MkdirAll(filepath.Join(containers.ReleasesRoot, "current"), 0o755); err != nil {
		return err
	}
	fmt.Fprintln(out, "Starting the Paperboat server (migrations, server, HTTPS proxy).")
	if err := installService(ctx); err != nil {
		return err
	}
	if err := waitServerReady(ctx, in.dir, c.Images.Server, started, out); err != nil {
		return err
	}
	timeout := serverHTTPSTimeout
	if in.existing {
		timeout = time.Minute
	}
	if err := waitPublicHTTPS(ctx, *c, timeout); err != nil {
		return err
	}
	printServerDone(out, in)
	return nil
}

func ensureServerImages(ctx context.Context, c containers.ServerConfig, out io.Writer) error {
	for _, image := range []string{c.Images.Server, c.Images.Proxy} {
		fmt.Fprintf(out, "Preparing image %s\n", image)
		pull, cancel := context.WithTimeout(ctx, 5*time.Minute)
		err := containers.EnsureImage(pull, image)
		cancel()
		if err != nil {
			return fmt.Errorf("%w: %w", commandError("image "+image+" is not available; check network access to the registry and rerun, nothing was changed"), err)
		}
	}
	return nil
}

// checkServerHost runs before a first install changes anything: the ports Caddy and the server bind are free, and
// the API name resolves (Let's Encrypt reaches this host through it).
func checkServerHost(c containers.ServerConfig) error {
	for _, address := range []string{":80", ":443", "127.0.0.1:8080"} {
		listener, err := net.Listen("tcp", address)
		if err != nil {
			return commandError(fmt.Sprintf("port %s is in use on this host; the server's HTTPS proxy and API need it, stop what holds it (ss -ltnp) and rerun", strings.TrimPrefix(address, ":")))
		}
		listener.Close()
	}
	lookup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, host := range []string{c.APIHost(), c.DownloadHost()} {
		if addresses, err := net.DefaultResolver.LookupHost(lookup, host); err != nil || len(addresses) == 0 {
			return commandError(fmt.Sprintf("%s does not resolve: create an A (and AAAA) record for it pointing at this host's public address, then rerun", host))
		}
	}
	return nil
}

// waitServerReady waits for the service to report this server image ready, and fails as soon as it reports a failure.
func waitServerReady(ctx context.Context, dir, image string, since time.Time, out io.Writer) error {
	wait, cancel := context.WithTimeout(ctx, serverInstallTimeout)
	defer cancel()
	for {
		status, err := containers.ReadServerStatus(dir)
		if err == nil && !status.At.Before(since) && status.ServerImage == image {
			switch status.State {
			case "ready":
				return nil
			case "failed":
				return commandError("the server did not start: " + status.Detail + " (pbh logs server shows more)")
			}
		}
		select {
		case <-wait.Done():
			return commandError("the server did not report ready within " + serverInstallTimeout.String() + "; check pbh status and pbh logs server")
		case <-time.After(time.Second):
		}
	}
}

func waitPublicHTTPS(ctx context.Context, c containers.ServerConfig, timeout time.Duration) error {
	wait, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	url := "https://" + c.APIHost() + "/healthz"
	var last error
	for {
		if last = serverProbe(wait, url); last == nil {
			return nil
		}
		select {
		case <-wait.Done():
			return fmt.Errorf("%w: %w", commandError(fmt.Sprintf("the server runs, but %s is not reachable over HTTPS: check that %s points at this host and that ports 80 and 443 are open to the internet (Let's Encrypt connects to them), then rerun pbh install", url, c.APIHost())), last)
		case <-time.After(3 * time.Second):
		}
	}
}

func printServerDone(out io.Writer, in serverInstall) {
	c := in.config
	if in.existing {
		fmt.Fprintf(out, "Paperboat server upgraded; https://%s is healthy.\n", c.APIHost())
		return
	}
	fmt.Fprintf(out, "Paperboat server installed: https://%s\nSign in with %s: that account is the first operator.\nBack up the database where it runs: pbh does not manage it.\n", c.APIHost(), c.Email)
}

// serverFiles is the content of every file an install replaces, to put back when it fails.
type serverFiles map[string][]byte // nil value: the file did not exist

func snapshotServerFiles(dir string, secrets map[string]string) (serverFiles, error) {
	paths := []string{filepath.Join(dir, containers.ServerConfigFile)}
	for name := range secrets {
		paths = append(paths, filepath.Join(containers.ServerSecretsDir(dir), name))
	}
	files := serverFiles{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			files[path] = nil
			continue
		}
		if err != nil {
			return nil, err
		}
		files[path] = data
	}
	return files, nil
}

// rollbackServerInstall restores the files an install replaced. A first install also stops the service; an upgrade
// restarts the previous release and waits until it serves again.
func rollbackServerInstall(ctx context.Context, in serverInstall, files serverFiles, out io.Writer) error {
	if !in.existing {
		// Its secret files stay owner-only in the state directory; a rerun replaces them.
		if err := stopInstallation(ctx); err != nil {
			return err
		}
		return os.Remove(filepath.Join(in.dir, containers.ServerConfigFile))
	}
	fmt.Fprintln(out, "Upgrade failed; restoring the previous server release.")
	var errs []error
	for path, data := range files {
		if data == nil {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
			continue
		}
		errs = append(errs, containers.WritePrivateFile(path, data))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	since := time.Now()
	if err := installService(ctx); err != nil {
		return err
	}
	if err := waitServerReady(ctx, in.dir, in.previous.Images.Server, since, out); err != nil {
		return fmt.Errorf("%w: %w", commandError("the previous release did not come back either"), err)
	}
	fmt.Fprintln(out, "The previous server release serves again.")
	return nil
}
