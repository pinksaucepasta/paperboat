//go:build windows

package main

import (
	"errors"
	"image/color"
	"os"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/pinksaucepasta/paperboat/cli/internal/tray"
)

// trayIconBytes is the notification area icon: one .ico with the frames for 100, 125, 150 and 200% scaling.
func trayIconBytes(icon tray.Icon, ink color.NRGBA) []byte {
	return tray.ICO(icon, ink, 16, 20, 24, 32)
}

const personalizeKey = `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`

// panelIsDark reads the taskbar's theme (Settings > Personalization > Colors, "Windows mode"); Windows does not
// recolour tray icons, so the app picks white or black itself. Without the value the taskbar is dark (Windows 10).
func panelIsDark() bool {
	key, err := registry.OpenKey(registry.CURRENT_USER, personalizeKey, registry.QUERY_VALUE)
	if err != nil {
		return true
	}
	defer key.Close()
	light, _, err := key.GetIntegerValue("SystemUsesLightTheme")
	return err != nil || light == 0
}

// watchPanelTheme calls changed when the taskbar theme changes, blocking in RegNotifyChangeKeyValue.
func watchPanelTheme(changed func(bool)) {
	go func() {
		key, err := registry.OpenKey(registry.CURRENT_USER, personalizeKey, registry.QUERY_VALUE|registry.NOTIFY)
		if err != nil {
			return
		}
		defer key.Close()
		last := panelIsDark()
		for {
			if windows.RegNotifyChangeKeyValue(windows.Handle(key), false, windows.REG_NOTIFY_CHANGE_LAST_SET, 0, false) != nil {
				return
			}
			if dark := panelIsDark(); dark != last {
				last = dark
				changed(dark)
			}
		}
	}()
}

var (
	user32                  = windows.NewLazySystemDLL("user32.dll")
	shell32                 = windows.NewLazySystemDLL("shell32.dll")
	kernel32                = windows.NewLazySystemDLL("kernel32.dll")
	procShellNotifyIcon     = shell32.NewProc("Shell_NotifyIconW")
	procSetWindowLongPtr    = user32.NewProc("SetWindowLongPtrW")
	procCallWindowProc      = user32.NewProc("CallWindowProcW")
	procCreateIconFromResEx = user32.NewProc("CreateIconFromResourceEx")
	procOpenClipboard       = user32.NewProc("OpenClipboard")
	procEmptyClipboard      = user32.NewProc("EmptyClipboard")
	procSetClipboardData    = user32.NewProc("SetClipboardData")
	procCloseClipboard      = user32.NewProc("CloseClipboard")
	procGlobalAlloc         = kernel32.NewProc("GlobalAlloc")
	procGlobalLock          = kernel32.NewProc("GlobalLock")
	procGlobalUnlock        = kernel32.NewProc("GlobalUnlock")
	procGlobalFree          = kernel32.NewProc("GlobalFree")
	procMoveMemory          = kernel32.NewProc("RtlMoveMemory")
	balloon                 balloonState
	systrayClass                   = "SystrayClass" // fyne.io/systray's hidden window class
	systrayIconID           uint32 = 100            // and its notification icon's ID
)

// notifyIconData is NOTIFYICONDATAW (Vista layout).
type notifyIconData struct {
	Size             uint32
	Wnd              windows.Handle
	ID               uint32
	Flags            uint32
	CallbackMessage  uint32
	Icon             windows.Handle
	Tip              [128]uint16
	State            uint32
	StateMask        uint32
	Info             [256]uint16
	TimeoutOrVersion uint32
	InfoTitle        [64]uint16
	InfoFlags        uint32
	GUIDItem         windows.GUID
	BalloonIcon      windows.Handle
}

const (
	nimModify            = 0x1
	nifInfo              = 0x10
	niifUser             = 0x4
	niifLargeIcon        = 0x20
	ninBalloonUserClick  = 0x405
	wmSystrayMessage     = 0x401       // fyne.io/systray's callback message (WM_USER + 1)
	gwlpWndProc          = ^uintptr(3) // -4
	gmemMoveable         = 0x2
	cfUnicodeText        = 13
	lrDefaultColor       = 0
	iconResourceVersion3 = 0x00030000
)

// balloonState is the notification area window, found once, and the action of the last notification shown.
type balloonState struct {
	once     sync.Once
	window   windows.Handle
	original uintptr
	icon     windows.Handle
	mu       sync.Mutex
	action   string
	click    func(string)
}

// notify shows n as the notification area icon's balloon, which Windows 10 and 11 present as a toast under the
// app's name. A click on it runs n's action (NIN_BALLOONUSERCLICK, caught in a subclass of the icon's window).
func (b *systrayBackend) notify(n tray.Notification) {
	balloon.once.Do(func() { balloon.setup(b.click) })
	if balloon.window == 0 {
		return
	}
	balloon.mu.Lock()
	balloon.action = n.Action
	balloon.mu.Unlock()
	data := notifyIconData{Wnd: balloon.window, ID: systrayIconID, Flags: nifInfo, InfoFlags: niifUser | niifLargeIcon, BalloonIcon: balloon.icon}
	data.Size = uint32(unsafe.Sizeof(data))
	copyUTF16(data.InfoTitle[:], n.Title)
	copyUTF16(data.Info[:], n.Body)
	_, _, _ = procShellNotifyIcon.Call(nimModify, uintptr(unsafe.Pointer(&data)))
}

func copyUTF16(dst []uint16, text string) {
	encoded, _ := windows.UTF16FromString(text)
	if len(encoded) > len(dst) {
		encoded = append(encoded[:len(dst)-1], 0)
	}
	copy(dst, encoded)
}

func (s *balloonState) setup(click func(string)) {
	s.click = click
	pid := uint32(os.Getpid())
	finder := syscall.NewCallback(func(hwnd windows.HWND, _ uintptr) uintptr {
		var owner uint32
		_, _ = windows.GetWindowThreadProcessId(hwnd, &owner)
		if owner != pid {
			return 1
		}
		name := make([]uint16, 64)
		if n, err := windows.GetClassName(hwnd, &name[0], int32(len(name))); err == nil && windows.UTF16ToString(name[:n]) == systrayClass {
			s.window = windows.Handle(hwnd)
			return 0
		}
		return 1
	})
	_ = windows.EnumWindows(finder, nil)
	if s.window == 0 {
		return
	}
	if png := tray.AppIconPNG(64); len(png) > 0 {
		icon, _, _ := procCreateIconFromResEx.Call(uintptr(unsafe.Pointer(&png[0])), uintptr(len(png)), 1, iconResourceVersion3, 64, 64, lrDefaultColor)
		s.icon = windows.Handle(icon)
	}
	s.original, _, _ = procSetWindowLongPtr.Call(uintptr(s.window), gwlpWndProc, syscall.NewCallback(s.windowProc))
}

func (s *balloonState) windowProc(hwnd, message, wParam, lParam uintptr) uintptr {
	if message == wmSystrayMessage && lParam&0xffff == ninBalloonUserClick {
		s.mu.Lock()
		action := s.action
		s.mu.Unlock()
		if action != "" {
			go s.click(action)
		}
	}
	result, _, _ := procCallWindowProc.Call(s.original, hwnd, message, wParam, lParam)
	return result
}

// copy puts text on the clipboard as CF_UNICODETEXT.
func (b *systrayBackend) copy(text string) error {
	encoded, err := windows.UTF16FromString(text)
	if err != nil {
		return err
	}
	if ok, _, _ := procOpenClipboard.Call(0); ok == 0 {
		return errors.New("the clipboard is in use by another program")
	}
	defer procCloseClipboard.Call()
	_, _, _ = procEmptyClipboard.Call()
	size := uintptr(len(encoded) * 2)
	memory, _, _ := procGlobalAlloc.Call(gmemMoveable, size)
	if memory == 0 {
		return errors.New("out of memory for the clipboard")
	}
	target, _, _ := procGlobalLock.Call(memory)
	if target == 0 {
		_, _, _ = procGlobalFree.Call(memory)
		return errors.New("the clipboard memory could not be locked")
	}
	_, _, _ = procMoveMemory.Call(target, uintptr(unsafe.Pointer(&encoded[0])), size)
	_, _, _ = procGlobalUnlock.Call(memory)
	if set, _, _ := procSetClipboardData.Call(cfUnicodeText, memory); set == 0 {
		_, _, _ = procGlobalFree.Call(memory)
		return errors.New("the clipboard refused the text")
	}
	return nil
}
