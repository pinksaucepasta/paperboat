//go:build linux

package appcore

import (
	"errors"
	"sync"
	"sync/atomic"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/networkmonitor"
)

// Android denies net.Interfaces to apps, so the app lists its interfaces (Platform.Interfaces) and the peer transport
// reads them from there; without them machines on the same Wi-Fi cannot reach the device.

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
