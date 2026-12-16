//go:build linux

package mobile

import (
	"errors"
	"sync"
	"sync/atomic"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/networkmonitor"
)

// Android denies net.Interfaces to apps, so the device published no endpoint and machines on its Wi-Fi could never
// reach it (pbvm2 phone test 2026-12-15: endpoints_n=0). The app lists its interfaces (Platform.Interfaces) and the
// peer transport reads them from there (networkmonitor.UseInterfaceList, as tailscale-android does).

// interfacesPlatform is the open Core's platform; the interface getter is process-wide, so it reads whichever is
// current.
var (
	interfacesPlatform atomic.Pointer[Platform]
	registerInterfaces sync.Once
)

func useInterfacesFrom(platform Platform) {
	interfacesPlatform.Store(&platform)
	registerInterfaces.Do(func() { networkmonitor.UseInterfaceList(platformInterfaces) })
}

func platformInterfaces() (string, error) {
	platform := interfacesPlatform.Load()
	if platform == nil {
		return "", errors.New("the app has not listed its network interfaces")
	}
	return (*platform).Interfaces()
}
