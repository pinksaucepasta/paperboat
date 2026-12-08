//go:build darwin || linux

package hostruntimecmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
	"github.com/pinksaucepasta/paperboat/cli/internal/liveconnections"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

type unixUpdateParticipants struct {
	binary   string
	uid, gid int
}

func newUnixUpdateParticipants(binary string, uid, gid int) (updated.UnixParticipants, error) {
	layout, err := service.DefaultLayout(runtime.GOOS)
	if err != nil || binary != layout.Binary {
		return nil, errors.Join(updated.ErrInvalidConfig, err)
	}
	if uid < 0 || gid < 0 {
		return nil, updated.ErrInvalidConfig
	}
	// Initial installation starts updater readiness before committing its
	// metadata. Resolve the protected owner only when an activation probes it.
	return &unixUpdateParticipants{binary: binary, uid: uid, gid: gid}, nil
}

// updateProbeTimeout bounds one probe child: it answers in well under a second, and one hung child used to hold a
// whole readiness window (issue #141). Callers that wait for readiness probe again.
const updateProbeTimeout = 10 * time.Second

func (p *unixUpdateParticipants) Probe(ctx context.Context) (updated.UnixParticipantProbe, error) {
	var result updated.UnixParticipantProbe
	ctx, cancel := context.WithTimeout(ctx, updateProbeTimeout)
	defer cancel()
	body, err := p.run(ctx)
	if err != nil {
		return result, err
	}
	var probe localdaemon.UpdateProbe
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var extra any
	if decoder.Decode(&probe) != nil || decoder.Decode(&extra) != io.EOF || probe.Schema != localdaemon.UpdateProbeSchema {
		return result, errors.New("invalid enrolled daemon update probe")
	}
	return updated.UnixParticipantProbe{Version: probe.Version, UpdaterVersion: probe.UpdaterVersion, State: probe.State, Machines: probe.Machines, Running: probe.Running, Enabled: probe.Enabled, ControlPlaneUnavailableOnly: probe.ControlPlaneUnavailableOnly, Health: probe.Health}, nil
}

func (p *unixUpdateParticipants) Restart(ctx context.Context) error {
	_, err := p.run(ctx, "--restart")
	return err
}

// OpenConnections counts both ends an update would cut: the SSH streams and forwards the enrolled
// user's daemon carries as a client, and the SSH connections into this machine that the carrier
// bridges. It fails only when neither side can answer.
func (p *unixUpdateParticipants) OpenConnections(ctx context.Context) (liveconnections.Counts, error) {
	daemon, daemonErr := p.daemonConnections(ctx)
	incoming, carrierErr := hostinstall.CarrierOpenSSH(ctx)
	return liveconnections.Combine(daemon, daemonErr, incoming, carrierErr)
}

func (p *unixUpdateParticipants) daemonConnections(ctx context.Context) (liveconnections.Counts, error) {
	body, err := p.run(ctx, "--connections")
	if err != nil {
		return liveconnections.Counts{}, err
	}
	var reported localapi.OpenConnections
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var extra any
	if decoder.Decode(&reported) != nil || decoder.Decode(&extra) != io.EOF || reported.Schema != localapi.OpenConnectionsSchemaV1 || reported.SSH < 0 || reported.Forwards < 0 {
		return liveconnections.Counts{}, errors.New("invalid enrolled daemon open connections report")
	}
	return liveconnections.Counts{SSH: reported.SSH, Forwards: reported.Forwards}, nil
}

func (p *unixUpdateParticipants) run(ctx context.Context, flags ...string) ([]byte, error) {
	if ctx == nil {
		return nil, updated.ErrInvalidConfig
	}
	command, err := p.command(ctx, flags...)
	if err != nil {
		return nil, err
	}
	return runUpdateProbe(ctx, command)
}

// command is the probe child for flags, run as the enrolled user in its own process group (killed whole when
// ctx ends).
func (p *unixUpdateParticipants) command(ctx context.Context, flags ...string) (*exec.Cmd, error) {
	if p == nil || !filepath.IsAbs(p.binary) || p.uid < 0 || p.gid < 0 {
		return nil, updated.ErrInvalidConfig
	}
	owner, err := hostinstall.LoadEnrolledOwner(p.uid)
	if err != nil {
		return nil, err
	}
	if owner.GID != p.gid {
		return nil, updated.ErrInvalidConfig
	}
	arguments := append([]string{"daemon", "__update-probe"}, flags...)
	command := exec.CommandContext(ctx, p.binary, arguments...)
	command.Env = []string{"HOME=" + owner.Home, "USER=" + owner.User, "LOGNAME=" + owner.User, "PATH=/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"}
	if runtime.GOOS == "linux" {
		command.Env = append(command.Env, "XDG_RUNTIME_DIR=/run/user/"+strconv.Itoa(owner.UID))
	}
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Credential: &syscall.Credential{Uid: uint32(owner.UID), Gid: uint32(owner.GID), Groups: []uint32{uint32(owner.GID)}}}
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
	command.WaitDelay = time.Second
	return command, nil
}

func runUpdateProbe(ctx context.Context, command *exec.Cmd) ([]byte, error) {
	var output boundedUpdateProbeOutput
	command.Stdout = &output
	// The child runs as the user, so its text is bounded and stripped before it joins the updater's error.
	reason := &tailBuffer{limit: 2048}
	command.Stderr = reason
	if err := command.Run(); err != nil {
		failure := errors.New("enrolled daemon update probe failed")
		if text := printableLine(reason.String()); text != "" {
			failure = errors.New("enrolled daemon update probe failed: " + text)
		}
		return nil, errors.Join(failure, err, ctx.Err())
	}
	return output.Bytes(), nil
}

func printableLine(text string) string {
	return strings.Map(func(r rune) rune {
		if r != utf8.RuneError && unicode.IsPrint(r) {
			return r
		}
		return -1
	}, strings.Join(strings.Fields(text), " "))
}

type boundedUpdateProbeOutput struct{ buffer bytes.Buffer }

func (b *boundedUpdateProbeOutput) Bytes() []byte { return b.buffer.Bytes() }

func (b *boundedUpdateProbeOutput) Write(data []byte) (int, error) {
	if len(data) > (8<<10)-b.buffer.Len() {
		return 0, errors.New("enrolled daemon update probe exceeded output limit")
	}
	return b.buffer.Write(data)
}
