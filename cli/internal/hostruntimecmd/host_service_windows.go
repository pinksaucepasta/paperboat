//go:build windows

package hostruntimecmd

import (
	"context"
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostservice"
)

// ExecuteHostService runs the legacy privileged availability endpoint as a
// native named-pipe server. New installations use hostd, but keeping this
// entry real is required for idempotent repair of existing installations.
func ExecuteHostService(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("pb daemon __runtime-host-service", flag.ContinueOnError)
	flags.SetOutput(stderr)
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		fmt.Fprintln(stderr, "pb: invalid host-service invocation")
		return 2
	}
	config, err := hostinstall.LoadWindowsRuntimeConfig()
	if err != nil {
		return finishRuntimeCommand(ctx, "daemon", stderr, err, 1)
	}
	root := hostinstall.WindowsProgramDataRoot()
	applier := hostservice.NewPlatformApplier(filepath.Join(root, "power-baseline.json"))
	authorizedKeys, err := hostservice.NewWindowsAuthorizedKeys()
	if err != nil {
		return finishRuntimeCommand(ctx, "daemon", stderr, err, 1)
	}
	server, err := hostservice.New(hostservice.Config{SocketPath: hostservice.DefaultSocketPath(), StatePath: filepath.Join(root, "availability-policy.json"), SID: config.OwnerSID, Applier: applier, Version: buildinfo.Version, AuthorizedKeys: authorizedKeys})
	if err != nil {
		return finishRuntimeCommand(ctx, "daemon", stderr, err, 1)
	}
	if err := server.Run(ctx); err != nil && !runtimeCausesOnly(err, context.Canceled) {
		return finishRuntimeCommand(ctx, "daemon", stderr, err, 1)
	}
	return 0
}
