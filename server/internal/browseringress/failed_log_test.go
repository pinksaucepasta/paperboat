package browseringress

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/browseraccess"
)

// Golden run 2026-12-17: ~90 WARN "browser ingress failed" cause="context canceled" were edge requests whose visitor
// left. A cancelled decision logs nothing and still returns its error; a real failure still warns.
func TestFailedWarnsOnlyForLiveRequests(t *testing.T) {
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(previous)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cause := errors.New("take session lock: context canceled")
	if err := failed(ctx, browseraccess.Authorization{}, "usage", cause); err != cause {
		t.Fatalf("error changed: %v", err)
	}
	if strings.Contains(buf.String(), "browser ingress failed") {
		t.Fatalf("cancelled request warned: %q", buf.String())
	}
	// A server deadline is a slow decision, not a visitor leaving: it still warns.
	expired, stop := context.WithTimeout(context.Background(), 0)
	defer stop()
	<-expired.Done()
	failed(expired, browseraccess.Authorization{}, "usage", context.DeadlineExceeded)
	if !strings.Contains(buf.String(), "browser ingress failed") {
		t.Fatalf("deadline did not warn: %q", buf.String())
	}
	buf.Reset()
	if err := failed(context.Background(), browseraccess.Authorization{}, "usage", cause); err != cause {
		t.Fatalf("error changed: %v", err)
	}
	if !strings.Contains(buf.String(), "browser ingress failed") {
		t.Fatalf("live failure did not warn: %q", buf.String())
	}
}
