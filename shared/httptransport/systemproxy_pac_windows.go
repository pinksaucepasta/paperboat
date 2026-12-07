//go:build windows

package httptransport

import (
	"context"
	"errors"
	"net/url"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// WinHttpGetProxyForUrl runs the PAC script (the configured auto-config URL, else WPAD discovery over DHCP and DNS)
// in the OS, as Tailscale does (ref/tailscale/net/tshttpproxy/tshttpproxy_windows.go, BSD-3-Clause).

var (
	winhttp                   = windows.NewLazySystemDLL("winhttp.dll")
	procWinHttpOpen           = winhttp.NewProc("WinHttpOpen")
	procWinHttpCloseHandle    = winhttp.NewProc("WinHttpCloseHandle")
	procWinHttpGetProxyForUrl = winhttp.NewProc("WinHttpGetProxyForUrl")
	procGlobalFree            = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalFree")
)

const (
	winHTTPAccessTypeNoProxy    = 1
	winHTTPAutoProxyAutoDetect  = 0x1
	winHTTPAutoProxyConfigURL   = 0x2
	winHTTPAutoDetectTypeDHCP   = 0x1
	winHTTPAutoDetectTypeDNSA   = 0x2
	errorWinHTTPLoginFailure    = 12015
	winHTTPSettingsKey          = `SOFTWARE\Microsoft\Windows\CurrentVersion\Internet Settings\WinHttp`
	winHTTPAccessTypeNamedProxy = 3
	// winHTTPAutoProxyAllowAutoconfig lets auto-detect also use the configured script (Windows 10 1703, build
	// 15063, and later; earlier builds refuse the flag), as Tailscale sets it.
	winHTTPAutoProxyAllowAutoconfig = 0x100
	win10Build1703                  = 15063
)

type winHTTPAutoProxyOptions struct {
	Flags                 uint32
	AutoDetectFlags       uint32
	AutoConfigURL         *uint16
	_                     uintptr
	_                     uint32
	AutoLogonIfChallenged int32
}

type winHTTPProxyInfo struct {
	AccessType  uint32
	Proxy       *uint16
	ProxyBypass *uint16
}

func init() { pacEvaluate = winHTTPEvaluate }

// wpadDisabled is the documented machine switch that turns WPAD off (DisableWpad=1); auto-detect is skipped then.
func wpadDisabled() bool {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, winHTTPSettingsKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer key.Close()
	value, _, err := key.GetIntegerValue("DisableWpad")
	return err == nil && value == 1
}

func winHTTPEvaluate(ctx context.Context, snapshot ProxySnapshot, target *url.URL) (string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	agent, _ := windows.UTF16PtrFromString("Paperboat")
	session, _, callErr := procWinHttpOpen.Call(uintptr(unsafe.Pointer(agent)), winHTTPAccessTypeNoProxy, 0, 0, 0)
	if session == 0 {
		return "", callErr
	}
	defer procWinHttpCloseHandle.Call(session)
	options := winHTTPAutoProxyOptions{}
	if snapshot.PACURL != "" {
		configURL, err := windows.UTF16PtrFromString(snapshot.PACURL)
		if err != nil {
			return "", err
		}
		options.Flags, options.AutoConfigURL = winHTTPAutoProxyConfigURL, configURL
	} else {
		options.Flags, options.AutoDetectFlags = winHTTPAutoProxyAutoDetect, winHTTPAutoDetectTypeDHCP|winHTTPAutoDetectTypeDNSA
		if windows.RtlGetVersion().BuildNumber >= win10Build1703 {
			options.Flags |= winHTTPAutoProxyAllowAutoconfig
		}
	}
	targetText, err := windows.UTF16PtrFromString(target.String())
	if err != nil {
		return "", err
	}
	var info winHTTPProxyInfo
	ok, _, callErr := procWinHttpGetProxyForUrl.Call(session, uintptr(unsafe.Pointer(targetText)), uintptr(unsafe.Pointer(&options)), uintptr(unsafe.Pointer(&info)))
	if ok == 0 && errors.Is(callErr, syscall.Errno(errorWinHTTPLoginFailure)) {
		// The PAC server asked for Windows sign-in: retry with the machine's credentials, as Microsoft documents.
		options.AutoLogonIfChallenged = 1
		ok, _, callErr = procWinHttpGetProxyForUrl.Call(session, uintptr(unsafe.Pointer(targetText)), uintptr(unsafe.Pointer(&options)), uintptr(unsafe.Pointer(&info)))
	}
	if ok == 0 {
		return "", callErr
	}
	defer func() {
		for _, p := range []*uint16{info.Proxy, info.ProxyBypass} {
			if p != nil {
				procGlobalFree.Call(uintptr(unsafe.Pointer(p)))
			}
		}
	}()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if info.AccessType != winHTTPAccessTypeNamedProxy || info.Proxy == nil {
		return "DIRECT", nil
	}
	return winHTTPAnswer(windows.UTF16PtrToString(info.Proxy), target.Scheme), nil
}
