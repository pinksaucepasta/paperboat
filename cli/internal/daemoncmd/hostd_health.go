package daemoncmd

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// HostdHealth is what this computer's Paperboat host service (hostd) shows this account. Exec, files, terminals and
// the machine's online state go through it, and the local daemon reports itself ready without it (G-25: a failed
// update left no hostd while pb service status said running). pb doctor and pb service status both read it here.
type HostdHealth struct {
	// Installed: this computer has the native installation, so a host service is expected.
	Installed bool `json:"installed"`
	// Running: its local socket accepts connections.
	Running bool `json:"running"`
	// Answering: it answered the authenticated local health request.
	Answering bool `json:"answering"`
	// Version is the release it runs; empty when it does not answer, or is from before it said.
	Version string `json:"version"`
}

// Down reports an expected host service that does not serve.
func (h HostdHealth) Down() bool { return h.Installed && !h.Answering }

// hostdTarget is how the host service is reached.
type hostdTarget struct {
	installed func() bool
	dial      func(context.Context) error
	// ask sends the local health request and returns the running release, empty when hostd does not say.
	ask func(context.Context) (string, error)
}

// A hostd restart or hand-over (an update starts the next generation before the serving one exits) refuses
// connections for a moment; the probe retries for this long (inside doctor's 10 s probe budget, with one attempt of
// up to 3 s) before it reports the service down. A refusal cannot tell a restart from a stopped service (a stopped
// one leaves its socket file too).
const (
	hostdWindow   = 6 * time.Second
	hostdInterval = 500 * time.Millisecond
	hostdAttempt  = 3 * time.Second
)

// ProbeHostd checks this account's host service without starting or changing anything. An error means this computer
// could not be checked.
func ProbeHostd(ctx context.Context) (HostdHealth, error) {
	target, err := installedHostdTarget()
	if err != nil {
		return HostdHealth{}, err
	}
	return probeHostd(ctx, target, hostdWindow, hostdInterval), nil
}

func probeHostd(ctx context.Context, target hostdTarget, window, interval time.Duration) HostdHealth {
	if !target.installed() {
		return HostdHealth{}
	}
	deadline := time.Now().Add(window)
	for {
		health := askHostdOnce(ctx, target)
		if health.Answering || !time.Now().Before(deadline) || ctx.Err() != nil {
			return health
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return health
		case <-timer.C:
		}
	}
}

func askHostdOnce(ctx context.Context, target hostdTarget) HostdHealth {
	ctx, cancel := context.WithTimeout(ctx, hostdAttempt)
	defer cancel()
	health := HostdHealth{Installed: true}
	if target.dial(ctx) != nil {
		return health
	}
	health.Running = true
	if version, err := target.ask(ctx); err == nil {
		health.Answering, health.Version = true, version
	}
	return health
}

// installedHostdTarget: hostd runs inside the host child (pb daemon __host) on every OS, so its health is paperboatd's
// admin status: running is the host child alive, answering is it ready. An install record this account may not read
// (root/ is for administrators only) still means an installed computer.
func installedHostdTarget() (hostdTarget, error) {
	var status adminapi.Status // dial's answer, read by ask in the same attempt: one admin call per attempt
	return hostdTarget{
		installed: func() bool {
			_, err := os.Stat(statedir.InstallFile())
			return err == nil || errors.Is(err, fs.ErrPermission)
		},
		dial: func(ctx context.Context) error {
			var err error
			if status, err = AdminStatus(ctx); err == nil && !status.HostRunning {
				err = errors.New("the Paperboat host process is not running")
			}
			return err
		},
		ask: func(context.Context) (string, error) {
			if !status.HostReady {
				return "", errors.New("the Paperboat host process is not ready")
			}
			return status.Version, nil
		},
	}, nil
}
