package daemoncmd

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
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

// askHostd is the local health request: hostd's lifecycle status, with the installation token. Only then is the
// release asked for; a hostd that refuses that question still answers.
func askHostd(ctx context.Context, client hostdproto.WorkerControlClient) (string, error) {
	response, err := client.Request(ctx, hostdproto.Status{State: hostdproto.StateEmpty})
	if err != nil {
		return "", err
	}
	if _, ok := response.(*hostdproto.Status); !ok {
		return "", hostdproto.ErrInvalidFrame
	}
	answer, err := hostdproto.Diagnostics(ctx, client, procdiag.ProcessHostd, procdiag.ItemVersion)
	if err != nil {
		return "", nil
	}
	return answer.Version, nil
}
