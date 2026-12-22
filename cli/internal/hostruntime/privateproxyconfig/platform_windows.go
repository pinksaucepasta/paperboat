//go:build windows

package privateproxyconfig

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const internetSettingsKey = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`

var (
	advapi32           = windows.NewLazySystemDLL("advapi32.dll")
	wininet            = windows.NewLazySystemDLL("wininet.dll")
	regSetValueExW     = advapi32.NewProc("RegSetValueExW")
	internetSetOptionW = wininet.NewProc("InternetSetOptionW")
)

type currentUserRegistry struct{}

// PersonalUser: HKCU is the hive of this process's own user, so the setting always is the account's that runs hostd and
// never another user's. The session does not matter: a hostd started at boot runs before the user signs in.
func (currentUserRegistry) PersonalUser(context.Context) (bool, error) {
	user, err := windows.GetCurrentThreadEffectiveToken().GetTokenUser()
	if err != nil {
		return false, err
	}
	for _, service := range []windows.WELL_KNOWN_SID_TYPE{windows.WinLocalSystemSid, windows.WinLocalServiceSid, windows.WinNetworkServiceSid} {
		if user.User.Sid.IsWellKnown(service) {
			return false, nil
		}
	}
	return true, nil
}

func (currentUserRegistry) OtherProxy(context.Context) (bool, error) {
	// Computer policy "Make proxy settings per-machine": Windows then ignores every user's own settings.
	if perUser, ok, err := registryNumber(registry.LOCAL_MACHINE, `Software\Policies\Microsoft\Windows\CurrentVersion\Internet Settings`, "ProxySettingsPerUser"); err != nil || ok && perUser == 0 {
		return true, err
	}
	enabled, _, err := registryNumber(registry.CURRENT_USER, internetSettingsKey, "ProxyEnable")
	return enabled != 0, err
}

func registryNumber(root registry.Key, path, name string) (value uint64, ok bool, resultErr error) {
	key, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	defer func() { resultErr = errors.Join(resultErr, key.Close()) }()
	value, _, err = key.GetIntegerValue(name)
	if errors.Is(err, registry.ErrNotExist) {
		return 0, false, nil
	}
	return value, err == nil, err
}

func (currentUserRegistry) GetAutoConfigURL(context.Context) (valueResult RegistryValue, resultErr error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, internetSettingsKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) { // a profile nobody has signed in to yet
		return RegistryValue{}, nil
	}
	if err != nil {
		return RegistryValue{}, err
	}
	defer func() {
		if err := key.Close(); err != nil {
			resultErr = errors.Join(resultErr, err)
			valueResult = RegistryValue{}
		}
	}()
	value, kind, err := key.GetStringValue("AutoConfigURL")
	if errors.Is(err, registry.ErrNotExist) {
		return RegistryValue{}, nil
	}
	if err == nil {
		return RegistryValue{Exists: true, Kind: kind, Data: []byte(value)}, nil
	}
	if !errors.Is(err, registry.ErrUnexpectedType) {
		return RegistryValue{}, err
	}
	length, _, err := key.GetValue("AutoConfigURL", nil)
	if errors.Is(err, registry.ErrNotExist) {
		return RegistryValue{}, nil
	}
	if err != nil {
		return RegistryValue{}, err
	}
	data := make([]byte, length)
	length, kind, err = key.GetValue("AutoConfigURL", data)
	if err != nil {
		return RegistryValue{}, err
	}
	data = data[:length]
	return RegistryValue{Exists: true, Kind: kind, Data: data}, nil
}

func (currentUserRegistry) SetAutoConfigURL(_ context.Context, value RegistryValue) (resultErr error) {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, internetSettingsKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, key.Close()) }()
	if !value.Exists {
		err = key.DeleteValue("AutoConfigURL")
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	if value.Kind == registry.SZ || value.Kind == registry.EXPAND_SZ {
		if value.Kind == registry.EXPAND_SZ {
			return key.SetExpandStringValue("AutoConfigURL", string(value.Data))
		}
		return key.SetStringValue("AutoConfigURL", string(value.Data))
	}
	name, err := windows.UTF16PtrFromString("AutoConfigURL")
	if err != nil {
		return err
	}
	var data *byte
	if len(value.Data) > 0 {
		data = &value.Data[0]
	}
	result, _, _ := regSetValueExW.Call(uintptr(key), uintptr(unsafe.Pointer(name)), 0, uintptr(value.Kind), uintptr(unsafe.Pointer(data)), uintptr(len(value.Data)))
	if result != 0 {
		return syscall.Errno(result)
	}
	return nil
}

// BroadcastInternetSettingsChanged tells WinINET programs of this session; Chrome and Edge watch the registry key itself,
// in every session (chromium net/proxy_resolution/win/proxy_config_service_win.cc).
func (currentUserRegistry) BroadcastInternetSettingsChanged(context.Context) error {
	const (
		internetOptionRefresh         = 37
		internetOptionSettingsChanged = 39
	)
	for _, option := range []uintptr{internetOptionSettingsChanged, internetOptionRefresh} {
		result, _, callErr := internetSetOptionW.Call(0, option, 0, 0)
		if result == 0 {
			return callErr
		}
	}
	return nil
}

func NewPlatformManager(stateRoot string) (*Manager, error) {
	return New(JournalPath(stateRoot), NewWindowsAdapter(currentUserRegistry{}))
}

// BrowserProxy reads what this user's Internet Settings do now.
func BrowserProxy(ctx context.Context) (Browser, error) {
	return adapterBrowser(ctx, NewWindowsAdapter(currentUserRegistry{}), windowsHasPAC)
}

func validateProxyJournal(file *os.File, _ os.FileInfo) error {
	handle := windows.Handle(file.Fd())
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errors.New("private proxy journal is a reparse point")
	}
	token := windows.GetCurrentThreadEffectiveToken()
	user, err := token.GetTokenUser()
	if err != nil {
		return err
	}
	if user == nil || user.User.Sid == nil || !user.User.Sid.IsValid() {
		return errors.New("current Windows token has no valid user")
	}
	// CreateFile uses the token's default owner when the atomic descriptor does
	// not specify O:. Elevated tokens may select Administrators rather than user.
	var length uint32
	err = windows.GetTokenInformation(token, windows.TokenOwner, nil, 0, &length)
	if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
		if err != nil {
			return err
		}
		return errors.New("Windows token owner query returned no buffer")
	}
	if uintptr(length) < unsafe.Sizeof(uintptr(0)) {
		return errors.New("Windows token owner buffer is invalid")
	}
	ownerBuffer := make([]byte, length)
	if err := windows.GetTokenInformation(token, windows.TokenOwner, &ownerBuffer[0], length, &length); err != nil {
		return err
	}
	owner := *(**windows.SID)(unsafe.Pointer(&ownerBuffer[0]))
	matches, err := windowssecurity.CheckHandleOwnerMatchesSID(handle, owner)
	runtime.KeepAlive(ownerBuffer)
	if err != nil {
		return err
	}
	if !matches {
		return errors.New("private proxy journal has an untrusted owner")
	}
	descriptor := "D:P(A;;FA;;;SY)(A;;FA;;;BA)"
	if !user.User.Sid.IsWellKnown(windows.WinLocalSystemSid) {
		descriptor += "(A;;FA;;;" + user.User.Sid.String() + ")"
	}
	matches, err = windowssecurity.CheckProtectedHandleDACLMatches(handle, descriptor)
	if err != nil {
		return err
	}
	if !matches {
		return errors.New("private proxy journal has an untrusted ACL")
	}
	return nil
}

// Journal publication already uses atomicfile MOVEFILE_WRITE_THROUGH. Windows
// directory FlushFileBuffers is unsupported, as in the hoststate store. A
// stale removed journal is safe to reconcile against its exact captured prior.
func syncProxyDirectory(string) error { return nil }
