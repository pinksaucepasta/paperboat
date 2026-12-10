//go:build !windows

package windowsopenssh

import (
	"context"
	"strings"
)

func collectLoopbackHealth(context.Context, Config, Result) (ServiceHealth, error) {
	return ServiceHealth{}, ErrInstallerUnavailable
}

// ownedServiceImage is service_windows.go's predicate for the platform-neutral tests: the exact registration
// InstallService writes. Nothing outside Windows registers PaperboatSshd.
func ownedServiceImage(command, account, serviceExecutable string) bool {
	return command == `"`+serviceExecutable+`" `+strings.Join(serviceArguments(), " ") && strings.EqualFold(account, "LocalSystem")
}
