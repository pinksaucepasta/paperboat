package containers

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"time"
)

func pollFixture(inspectErrs, probeErrs int) (func(context.Context, string) (containerInfo, bool, error), map[string]func(context.Context) (NodeReadiness, error)) {
	inspect := func(context.Context, string) (containerInfo, bool, error) {
		if inspectErrs > 0 {
			inspectErrs--
			return containerInfo{}, false, errors.New("docker busy")
		}
		return containerInfo{Owner: "me", Running: true, ImageID: "img"}, true, nil
	}
	probe := func(context.Context) (NodeReadiness, error) {
		if probeErrs != 0 {
			if probeErrs > 0 {
				probeErrs--
			}
			return NodeReadiness{}, errors.New("connection reset")
		}
		return NodeReadiness{Ready: true, ProcessEpoch: "new"}, nil
	}
	return inspect, map[string]func(context.Context) (NodeReadiness, error){"edge": probe}
}

func TestPollInstallationReadySurvivesTransientErrors(t *testing.T) {
	inspect, probes := pollFixture(2, 2)
	err := pollInstallationReady(context.Background(), "me", map[string]string{"edge": "img"}, map[string]string{"edge": "old"}, inspect, probes)
	if err != nil {
		t.Fatal(err)
	}
}

func TestPollInstallationReadyTimeoutNamesLastFailure(t *testing.T) {
	inspect, probes := pollFixture(0, -1)
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	err := pollInstallationReady(ctx, "me", map[string]string{"edge": "img"}, nil, inspect, probes)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "connection reset") {
		t.Fatalf("got %v", err)
	}
}

func TestPollInstallationReadyForeignContainerFailsAtOnce(t *testing.T) {
	_, probes := pollFixture(0, 0)
	inspect := func(context.Context, string) (containerInfo, bool, error) {
		return containerInfo{Owner: "other", Running: true}, true, nil
	}
	if err := pollInstallationReady(context.Background(), "me", nil, nil, inspect, probes); !errors.Is(err, errForeignContainer) {
		t.Fatalf("got %v", err)
	}
}

// A server that was just exchanged does not answer at once; what it says itself, and its last silence, are not hidden.
func TestReadinessWaitsForAnExchangedServer(t *testing.T) {
	silent := &url.Error{Op: "Get", URL: "http://api.example.test", Err: syscall.EAGAIN}
	asked := 0
	state, err := answeredReadiness(context.Background(), func(context.Context) (NodeReadiness, error) {
		switch asked++; asked {
		case 1:
			return NodeReadiness{}, silent
		case 2:
			return NodeReadiness{}, ResponseError{Status: 503}
		}
		return NodeReadiness{ProcessEpoch: "now"}, nil
	})
	if err != nil || state.ProcessEpoch != "now" {
		t.Fatalf("after two silences: %+v %v", state, err)
	}
	asked = 0
	if _, err = answeredReadiness(context.Background(), func(context.Context) (NodeReadiness, error) {
		asked++
		return NodeReadiness{}, ResponseError{Status: 401}
	}); err == nil || asked != 1 {
		t.Fatalf("a refusal was asked for %d times: %v", asked, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err = answeredReadiness(ctx, func(ctx context.Context) (NodeReadiness, error) {
		if ctx.Err() != nil {
			return NodeReadiness{}, ctx.Err()
		}
		return NodeReadiness{}, silent
	}); !errors.Is(err, syscall.EAGAIN) {
		t.Fatalf("a server that stays silent: %v", err)
	}
}
