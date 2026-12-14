//go:build !windows

package windowsopenssh

import "context"

func InstallService(context.Context, string, string, string, string, string) error {
	return ErrInstallerUnavailable
}
func RemoveServiceOwned(context.Context, Config) error { return ErrInstallerUnavailable }
func keepServices([]string) (func(context.Context) error, error) {
	return func(context.Context) error { return nil }, nil
}
