//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// A failed first install whose service could not be stopped keeps pb, its unit and its state: removing them under a
// service that still runs left nothing to run `pb uninstall` with (restored from TestFailedFirstInstallKeepsCLIWhenCleanupFails).
func TestFailedFirstInstallKeepsPbWhileTheServiceStillAnswers(t *testing.T) {
	h, _ := testHost(t, "linux")
	run := h.run
	h.run = func(ctx context.Context, name string, args ...string) error {
		if strings.Join(args, " ") == "stop paperboatd.service" {
			_ = run(ctx, name, args...)
			return errors.New("Job for paperboatd.service canceled")
		}
		return run(ctx, name, args...)
	}
	var started sync.Once
	h.ready = func(context.Context) error {
		started.Do(func() { listen(t, statedir.AdminSocket()) }) // the service answers but never becomes ready
		return errors.New("host child not ready")
	}
	request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}
	err := h.install(context.Background(), request, loginAccount, nil)
	if !errors.Is(err, ErrStillAnswering) || !strings.Contains(err.Error(), "run `pb uninstall`") {
		t.Fatalf("failed install with a running service = %v", err)
	}
	for _, path := range []string{h.binary, h.unitPath, statedir.InstallFile()} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%s removed although the service still runs: %v", path, err)
		}
	}
}
