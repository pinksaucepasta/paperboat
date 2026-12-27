package containers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const ownerLabel = "io.paperboat.pbh-owner"

// StartupTimeout bounds a runtime container from start to ready: certificates, registration and
// its first control pulls.
const StartupTimeout = 45 * time.Second

// DrainTimeout bounds a replaced tunnel process from release to exit: its whole shutdown budget
// (tunnel -shutdown-timeout, default 2 m), of which the carrier drain is half, plus a margin for the exit.
const DrainTimeout = 2*time.Minute + 5*time.Second

// HandoverTimeout bounds a tunnel handover: the replacement starts, then the serving one drains.
const HandoverTimeout = StartupTimeout + DrainTimeout
const commandTimeout = 15 * time.Second

// StopTimeout bounds stopping and removing a runtime container: docker stop waits up to the edge's whole
// drain (its --stop-timeout is DrainTimeout), plus the inspect and remove around it. A plain pbh stop
// gave the edge 5 s (docker stop --time 5), which cut its open temporary tunnel websockets mid-drain (1006, prod 12-05..12-11).
const StopTimeout = DrainTimeout + 2*commandTimeout

type Launcher struct {
	StateDir      string
	Images        Images
	ReadOnlyFiles []string
	Release       string // pbh's own version, passed with the Sentry DSN
}

func (l *Launcher) Validate(ctx context.Context, capability, componentDir string) error {
	image, err := l.Images.Image(capability)
	if err != nil {
		return err
	}
	if filepath.Dir(componentDir) != l.StateDir || filepath.Base(componentDir) != capability {
		return errors.New("runtime directory does not belong to this installation")
	}
	client, err := newNodeClient(capability, componentDir)
	if err != nil {
		return err
	}
	defer client.http.CloseIdleConnections()
	return EnsureImage(ctx, image, nil)
}

// EnsureImage pulls image when absent and requires it to match this Linux host,
// so a bad reference or registry failure surfaces before anything is changed. login is nil for a public image.
func EnsureImage(ctx context.Context, image string, login *RegistryLogin) error {
	if _, err := exec.LookPath("docker"); err != nil {
		return errors.New("Docker is not installed; run the self-host installer")
	}
	if _, err := docker(ctx, "info", "--format", "{{.ServerVersion}}"); err != nil {
		return errors.New("could not reach Docker; run sudo systemctl start docker and try again")
	}
	const format = `{"Os":{{json .Os}},"Architecture":{{json .Architecture}}}`
	b, err := docker(ctx, "image", "inspect", "--format", format, image)
	if err != nil {
		pull, cancel := context.WithTimeout(ctx, 2*time.Minute)
		err = login.pull(pull, image)
		cancel()
		if errors.Is(err, ErrRegistryLogin) {
			return err
		}
		if err != nil {
			return errors.New("could not download the container image; check registry access and the image setting")
		}
		b, err = docker(ctx, "image", "inspect", "--format", format, image)
	}
	if err != nil {
		return errors.New("could not inspect the container image")
	}
	var info struct{ Os, Architecture string }
	if json.Unmarshal(b, &info) != nil || info.Os != "linux" || info.Architecture != runtime.GOARCH {
		return errors.New("runtime image does not match this Linux host architecture")
	}
	return nil
}

func (l *Launcher) Run(ctx context.Context, capability, componentDir string, output io.Writer) (result error) {
	image, err := l.Images.Image(capability)
	if err != nil {
		return err
	}
	client, err := newNodeClient(capability, componentDir)
	if err != nil {
		return err
	}
	defer client.http.CloseIdleConnections()
	before, err := client.readiness(ctx)
	if err != nil {
		return err
	}
	owner := installationOwner(l.StateDir)
	name := containerName(owner, capability)
	imageID, err := resolvedImage(ctx, image)
	if err != nil {
		return err
	}
	info, exists, err := inspectContainer(ctx, name)
	if err != nil {
		return err
	}
	if exists && info.Owner != owner {
		return errors.New("this container belongs to another Paperboat installation; nothing was changed")
	}
	spec, err := l.runtimeSpec(ctx, capability, image)
	if err != nil {
		return err
	}
	adopted := exists && info.Running && info.ImageID == imageID && info.Spec == spec
	handedOver := false
	switch {
	case adopted:
	case capability == "tunnel" && exists && info.Running:
		if err := l.handOver(ctx, capability, image, name, owner, output); err != nil {
			return err
		}
		handedOver = true
	default:
		if err := removeOwned(ctx, name, owner); err != nil {
			return err
		}
		if err := l.startContainer(ctx, capability, image); err != nil {
			return err
		}
	}

	defer func() {
		// A readiness/control failure must not destroy an already serving process.
		if adopted && ctx.Err() == nil {
			return
		}
		cleanup, cancel := context.WithTimeout(context.Background(), StopTimeout)
		defer cancel()
		if err := removeRuntime(cleanup, l.StateDir, capability, ctx.Err() != nil); err != nil {
			result = errors.Join(result, err)
		}
	}()
	logsCtx, stopLogs := context.WithCancel(ctx)
	logs := exec.CommandContext(logsCtx, "docker", "logs", "--follow", name)
	logs.Stdout, logs.Stderr = output, output
	logs.WaitDelay = 2 * time.Second
	if err := logs.Start(); err != nil {
		stopLogs()
		return errors.New("could not read the container logs")
	}
	logsDone := make(chan error, 1)
	go func() { logsDone <- logs.Wait() }()
	defer func() { stopLogs(); <-logsDone }()
	ready, cancel := context.WithTimeout(ctx, StartupTimeout)
	previousEpoch := readinessBaseline(before.ProcessEpoch, adopted, handedOver)
	err = waitReady(ready, name, owner, client, previousEpoch)
	cancel()
	if err != nil {
		return exitError(name, err)
	}
	fmt.Fprintf(output, "Paperboat %s container ready.\n", capability)
	if capability == "tunnel" && !adopted {
		if err := certifySites(ctx, l.StateDir); err != nil {
			fmt.Fprintln(output, "The certificates of the websites in "+SitesFolder+" may take some minutes longer:", err)
		}
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			running, err := containerRunning(ctx, name, owner)
			if ctx.Err() != nil {
				// A stop during the poll kills its docker command: report the stop, not that failure.
				return ctx.Err()
			}
			if err != nil {
				return err
			}
			if !running {
				return &ChildExit{Err: fmt.Errorf("%w; supervisor will retry", errContainerExited), LastLine: lastOutputLine(name)}
			}
		}
	}
}

// handOver replaces a serving tunnel container without a gap. The new image starts beside it as
// <name>-next and inherits its sockets and process epoch (edge/internal/handover). The serving
// process releases them once the new one is warm, drains and exits on its own; then the new
// container takes the name. A replacement that exits or never takes over is removed, and the
// serving container keeps serving.
func (l *Launcher) handOver(ctx context.Context, capability, image, name, owner string, output io.Writer) error {
	next := name + "-next"
	if err := removeOwned(ctx, next, owner); err != nil {
		return err
	}
	if err := l.startContainerNamed(ctx, capability, image, next); err != nil {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, HandoverTimeout)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		serving, err := containerRunning(wait, name, owner)
		if err == nil && !serving {
			break
		}
		replacement, nextErr := containerRunning(wait, next, owner)
		if err == nil && nextErr == nil && !replacement {
			last := lastOutputLine(next)
			writeLogTail(output, next)
			cleanup, stop := context.WithTimeout(context.Background(), StopTimeout)
			defer stop()
			return errors.Join(&ChildExit{Err: fmt.Errorf("%w before taking over; the serving container keeps serving", errContainerExited), LastLine: last}, removeOwned(cleanup, next, owner))
		}
		select {
		case <-wait.Done():
			writeLogTail(output, next)
			cleanup, stop := context.WithTimeout(context.Background(), StopTimeout)
			defer stop()
			return errors.Join(fmt.Errorf("tunnel handover did not finish: %w", wait.Err()), err, nextErr, removeOwned(cleanup, next, owner))
		case <-ticker.C:
		}
	}
	if err := removeOwned(ctx, name, owner); err != nil {
		return err
	}
	if _, err := docker(ctx, "rename", next, name); err != nil {
		return errors.New("could not rename the new container; it keeps serving as " + next)
	}
	return nil
}

func waitReady(ctx context.Context, name, owner string, client *nodeClient, previousEpoch string) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		running, err := containerRunning(ctx, name, owner)
		if err != nil {
			return errors.Join(ctx.Err(), err)
		}
		if !running {
			return fmt.Errorf("%w before readiness", errContainerExited)
		}
		state, err := client.readiness(ctx)
		if err == nil && state.Ready && state.ProcessEpoch != previousEpoch {
			return nil
		}
		var response ResponseError
		if errors.As(err, &response) && response.Status == 401 {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("runtime container did not become ready: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func installationOwner(dir string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(dir)))
	return hex.EncodeToString(sum[:8])
}

func containerRunning(ctx context.Context, name, owner string) (bool, error) {
	info, exists, err := inspectContainer(ctx, name)
	if err != nil {
		return false, err
	}
	if !exists {
		return false, nil
	}
	if info.Owner != owner {
		return false, errors.New("container name belongs to another installation; nothing removed")
	}
	return info.Running, nil
}

type containerInfo struct {
	Owner   string `json:"owner"`
	Running bool   `json:"running"`
	ImageID string `json:"image_id"`
	Image   string `json:"image"` // as `docker run` named it
	Spec    string `json:"spec"`  // specLabel: the digest of what the container was started with
}

func inspectContainer(ctx context.Context, name string) (containerInfo, bool, error) {
	var info containerInfo
	// List existence separately so a daemon failure cannot be treated as an
	// absent container and silently replace its ownership.
	list, err := docker(ctx, "container", "ls", "-a", "--filter", "name=^/"+name+"$", "--format", "{{.Names}}")
	if err != nil {
		return info, false, fmt.Errorf("inspect Docker container inventory failed: %w", err)
	}
	if strings.TrimSpace(string(list)) == "" {
		return info, false, nil
	}
	b, err := docker(ctx, "inspect", "--format", `{"owner":{{json (index .Config.Labels "`+ownerLabel+`")}},"running":{{json .State.Running}},"image_id":{{json .Image}},"image":{{json .Config.Image}},"spec":{{json (index .Config.Labels "`+specLabel+`")}}}`, name)
	if err == nil {
		err = json.Unmarshal(b, &info)
	}
	if err != nil {
		return info, false, fmt.Errorf("inspect runtime container ownership failed: %w", err)
	}
	return info, true, nil
}

func removeOwned(ctx context.Context, name, owner string) error {
	info, exists, err := inspectContainer(ctx, name)
	if err != nil || !exists {
		return err
	}
	return removeOwnedContainer(ctx, name, owner, info)
}

func removeOwnedContainer(ctx context.Context, name, owner string, info containerInfo) error {
	if info.Owner != owner {
		return errors.New("container name belongs to another installation; nothing removed")
	}
	if info.Running {
		// No --time: the container's own stop timeout applies (the edge's is its drain, the relay's docker's default).
		stop, cancel := context.WithTimeout(ctx, StopTimeout)
		_, err := dockerWithDeadline(stop, "stop", name)
		cancel()
		if err != nil {
			return errors.New("could not stop the container; its data was kept")
		}
	}
	if _, err := docker(ctx, "rm", name); err != nil {
		return errors.New("could not remove the stopped container; its data was kept")
	}
	return nil
}

func docker(ctx context.Context, args ...string) ([]byte, error) {
	bounded, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	return dockerWithDeadline(bounded, args...)
}

func dockerWithDeadline(ctx context.Context, args ...string) ([]byte, error) {
	var out cappedOutput
	said := &lineTail{}
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdout, cmd.Stderr = &out, said
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("docker %s was cut off: %w (%w)", args[0], ctx.Err(), err)
		}
		if line := said.lastLine(); line != "" {
			return nil, fmt.Errorf("%w: %s", err, line)
		}
		return nil, err
	}
	if out.overflow {
		return nil, errors.New("Docker response exceeded its size limit")
	}
	return out.Bytes(), nil
}

type cappedOutput struct {
	buf      bytes.Buffer // not embedded: its ReadFrom (io.Copy, os/exec) would bypass Write's bound
	overflow bool
}

func (b *cappedOutput) Write(p []byte) (int, error) {
	n := len(p)
	remaining := (1 << 20) - b.buf.Len()
	if len(p) > remaining {
		b.overflow = true
		p = p[:remaining]
	}
	_, err := b.buf.Write(p)
	return n, err
}

func (b *cappedOutput) Bytes() []byte { return b.buf.Bytes() }
func (b *cappedOutput) Len() int      { return b.buf.Len() }

// readinessBaseline is the process epoch a container must differ from to count as ready. A fresh
// start must show a new epoch. An adopted container, and a replacement that took over by handover,
// serve under the epoch they already have (the handover inherits it on purpose), so any epoch is
// fine (the test host, 2026-11-05: a handed-over tunnel was killed 45 s later for "not becoming ready").
func readinessBaseline(servingEpoch string, adopted, handedOver bool) string {
	if adopted || handedOver {
		return ""
	}
	return servingEpoch
}
