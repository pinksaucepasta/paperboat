//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
)

func ConfigureBrowserDomain(ctx context.Context, domain string) (resultErr error) {
	owner, err := currentBootstrapSID()
	if err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	staged, cleanup, err := stageWindowsElevationExecutable(executable)
	if err != nil {
		return err
	}
	defer func() {
		if err := cleanup(); err != nil {
			resultErr = withCleanup("browser domain approval or its cleanup failed", resultErr, err)
		}
	}()
	return runElevatedStep(ctx, os.Stderr, "Setting up browser HTTPS...", elevation.ActionBrowserDomain, BrowserDomainRequest{Owner: owner, Domain: domain}, staged)
}

// stageWindowsElevationExecutable copies pb.exe to a temporary file so the elevated copy can run while the original
// image is replaced.
func stageWindowsElevationExecutable(sourcePath string) (string, func() error, error) {
	//paperboat:allow-source-policy atomic-replacement owner=hostruntime-install reason=staged-elevation-execution-copy
	temporary, err := os.CreateTemp("", "pb-elevation-*.exe")
	if err != nil {
		return "", func() error { return nil }, err
	}
	path := temporary.Name()
	cleanup := func() error { return os.Remove(path) }
	source, err := os.Open(sourcePath)
	if err != nil {
		return "", func() error { return nil }, errors.Join(err, temporary.Close(), cleanup())
	}
	_, copyErr := io.Copy(temporary, source)
	if err := errors.Join(copyErr, source.Close(), temporary.Close()); err != nil {
		return "", func() error { return nil }, errors.Join(err, cleanup())
	}
	return path, cleanup, nil
}
