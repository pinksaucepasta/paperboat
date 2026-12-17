//go:build !windows

package hostruntimecmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// askBrowserTrust is the install's one certificate prompt at the Mac's screen, `pb trust`'s OpTrust: paperboatd's
// guard start only checks trust (b967a9c9d5), and since the guard moved into paperboatd (a1bbd1c913) nothing in
// install asked, yet install said the certificate wasn't approved. Linux and Windows trust needs no prompt. It runs
// after the install step ended. A refused or unanswered dialog leaves trust pending; install still succeeds.
var askBrowserTrust = func(ctx context.Context) {
	if runtime.GOOS == "darwin" {
		askTrustAtScreen(ctx)
	}
}

// Seams for tests: the guard's status (one bounded probe), the OpTrust request, and the wait for a fresh guard.
var (
	trustGuardStatus = func(ctx context.Context) (machineguard.RuntimeStatus, error) {
		probe, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		guard, err := machineguard.Connect(probe, machineguard.DefaultSocket())
		if err != nil {
			return machineguard.RuntimeStatus{}, err
		}
		defer guard.Close()
		return guard.Status(probe)
	}
	requestTrust = func(ctx context.Context) error {
		_, err := adminapi.Call(ctx, adminapi.Request{Op: adminapi.OpTrust})
		return err
	}
	trustGuardWait, trustGuardPoll = 30 * time.Second, time.Second
)

func askTrustAtScreen(ctx context.Context) {
	status, err := trustGuardStatus(ctx)
	ready := func() bool { return err == nil && status.Ready && status.DefaultBrowserDomain != "" }
	if !ready() {
		// A fresh paperboatd opens the guard after the server names the local access domain (in_process.go).
		wait := newPairStep(os.Stderr, "Starting browser HTTPS for local services...")
		wait.spin()
		for deadline := time.Now().Add(trustGuardWait); !ready() && ctx.Err() == nil && time.Now().Before(deadline); {
			time.Sleep(trustGuardPoll)
			status, err = trustGuardStatus(ctx)
		}
		wait.endPending(!ready())
		if !ready() {
			fmt.Fprintln(os.Stderr, "Paperboat could not ask for the browser HTTPS certificate: its local service did not answer in time. Run `pb trust` while at this Mac.")
			return
		}
	}
	if status.TrustReady {
		return
	}
	step := newPairStep(os.Stderr, "Approve the Paperboat certificate in the dialog on this Mac's screen (admin password)...")
	step.spin()
	err = requestTrust(ctx)
	var refused *adminapi.Error
	if errors.As(err, &refused) && refused.Code == adminapi.CodeTrustPending {
		step.endPending(true) // not approved in time: the closing warning says how to finish (pb trust)
		return
	}
	step.end(err == nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Paperboat could not set up the browser HTTPS certificate:", err, "- run `pb trust` while at this Mac.")
	}
}
