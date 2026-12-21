//go:build darwin

package main

import (
	"bytes"
	"image/png"
	"log"
	"os"
	"runtime"
	"strconv"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"

	"github.com/pinksaucepasta/paperboat/cli/internal/tray"
)

// The macOS menu bar item is AppKit's NSStatusItem with an NSMenu, called through the Objective-C runtime with
// purego: pb is built without cgo for every platform (macOS releases are cross-built), and fyne.io/systray's macOS
// half is Objective-C that needs cgo. This file is the same few AppKit calls that systray_darwin.m makes, plus
// UNUserNotificationCenter for notifications, which fyne.io/systray does not have.

func init() { runtime.LockOSThread() } // AppKit runs on the main thread: main() must stay on it

var (
	sel = objc.RegisterName
	// selectors used more than once
	selAlloc, selInit, selRelease = sel("alloc"), sel("init"), sel("release")
	selString                     = sel("stringWithUTF8String:")
	selUTF8                       = sel("UTF8String")
	selAddItem, selSetTarget      = sel("addItem:"), sel("setTarget:")
	selPerformOnMain              = sel("performSelectorOnMainThread:withObject:waitUntilDone:")
	selDrain, selClicked          = sel("paperboatDrain"), sel("paperboatClicked:")
	selSwitched                   = sel("paperboatSwitched:")
	nsString                      objc.Class
	notificationsReady            bool
	notificationActions           sync.Map // request identifier: action
	notificationCounter           int
	presentOptions                uint64 = 1<<1 | 1<<3 | 1<<4 // sound, list, banner
)

type darwinBackend struct {
	click func(string)

	mu      sync.Mutex
	queue   []func()
	target  objc.ID
	item    objc.ID
	last    string // the menu text shown
	icon    tray.Icon
	hasIcon bool
}

func newBackend(click func(string)) backend { return &darwinBackend{click: click} }

func nsstr(text string) objc.ID { return objc.ID(nsString).Send(selString, text) }

func gostr(id objc.ID) string {
	if id == 0 {
		return ""
	}
	return objc.Send[string](id, selUTF8)
}

func (b *darwinBackend) run(ready func()) {
	for _, framework := range []string{
		"/System/Library/Frameworks/AppKit.framework/AppKit",
		"/System/Library/Frameworks/UserNotifications.framework/UserNotifications",
	} {
		if _, err := purego.Dlopen(framework, purego.RTLD_GLOBAL|purego.RTLD_NOW); err != nil {
			log.Fatalf("Paperboat menu: load %s: %v", framework, err)
		}
	}
	nsString = objc.GetClass("NSString")
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(selAlloc).Send(selInit)
	b.target = b.newTarget()
	app := objc.ID(objc.GetClass("NSApplication")).Send(sel("sharedApplication"))
	app.Send(sel("setActivationPolicy:"), 1) // accessory: no Dock icon, no app menu
	statusBar := objc.ID(objc.GetClass("NSStatusBar")).Send(sel("systemStatusBar"))
	b.item = statusBar.Send(sel("statusItemWithLength:"), float64(-1)) // NSVariableStatusItemLength
	b.item.Send(sel("retain"))
	b.setIcon(tray.IconConnecting)
	b.activateOnClick()
	b.setupNotifications()
	pool.Send(selRelease)
	ready()
	app.Send(sel("run"))
}

// newTarget registers the class whose instance receives menu clicks, main-thread work and notification responses.
func (b *darwinBackend) newTarget() objc.ID {
	class, err := objc.RegisterClass("PaperboatMenuTarget", objc.GetClass("NSObject"),
		[]*objc.Protocol{objc.GetProtocol("UNUserNotificationCenterDelegate")}, nil,
		[]objc.MethodDef{
			{Cmd: selDrain, Fn: func(objc.ID, objc.SEL) { b.drain() }},
			{Cmd: selClicked, Fn: func(_ objc.ID, _ objc.SEL, sender objc.ID) {
				// The item carries its action: a menu replaced while open still runs what the user clicked.
				if action := gostr(sender.Send(sel("representedObject"))); action != "" {
					go b.click(action)
				}
			}},
			// The connection switch in its menu row: the same action a click on a menu item runs.
			{Cmd: selSwitched, Fn: func(_ objc.ID, _ objc.SEL, sender objc.ID) {
				if action := gostr(sender.Send(sel("identifier"))); action != "" {
					b.last = "" // the switch already moved: the next menu is drawn even if its text is unchanged
					go b.click(action)
				}
			}},
			// The app is an accessory, so macOS counts it as frontmost while its menu is open: show banners then too.
			{Cmd: sel("userNotificationCenter:willPresentNotification:withCompletionHandler:"),
				Fn: func(_ objc.ID, _ objc.SEL, _, _ objc.ID, handler objc.Block) {
					callBlock(handler, uintptr(presentOptions))
				}},
			{Cmd: sel("userNotificationCenter:didReceiveNotificationResponse:withCompletionHandler:"),
				Fn: func(_ objc.ID, _ objc.SEL, _, response objc.ID, handler objc.Block) {
					identifier := gostr(response.Send(sel("notification")).Send(sel("request")).Send(sel("identifier")))
					if action, ok := notificationActions.LoadAndDelete(identifier); ok && action.(string) != "" {
						go b.click(action.(string))
					}
					callBlock(handler)
				}},
		})
	if err != nil {
		log.Fatalf("Paperboat menu: register the menu target: %v", err)
	}
	return objc.ID(class).Send(sel("new"))
}

// onMain runs f on the main thread, in order.
func (b *darwinBackend) onMain(f func()) {
	b.mu.Lock()
	b.queue = append(b.queue, f)
	b.mu.Unlock()
	b.target.Send(selPerformOnMain, selDrain, objc.ID(0), false)
}

func (b *darwinBackend) drain() {
	b.mu.Lock()
	queue := b.queue
	b.queue = nil
	b.mu.Unlock()
	for _, f := range queue {
		f()
	}
}

// activateApp makes the app active. It is an accessory app, so it is not while its status item menu is open, and
// AppKit draws a control in an inactive app grey: the connection switch had a grey track when on. Active (as in the
// macos-26 probe, where an active app's switch in a key window and in the menu is blue) it draws blue. It must be
// active before the menu opens: activating inside menuWillOpen: left no menu on screen (macos-26 screenshots).
func activateApp() {
	objc.ID(objc.GetClass("NSApplication")).Send(sel("sharedApplication")).Send(sel("activateIgnoringOtherApps:"), true)
}

var clickMonitor objc.Block // kept for the app's lifetime

// activateOnClick activates the app when the status item is pressed, before its menu starts tracking.
func (b *darwinBackend) activateOnClick() {
	clickMonitor = objc.NewBlock(func(_ objc.Block, event objc.ID) objc.ID {
		activateApp()
		return event
	})
	const leftMouseDown, rightMouseDown = 1 << 1, 1 << 3 // NSEventMaskLeftMouseDown, NSEventMaskRightMouseDown
	objc.ID(objc.GetClass("NSEvent")).Send(sel("addLocalMonitorForEventsMatchingMask:handler:"), uint64(leftMouseDown|rightMouseDown), clickMonitor)
}

// openMenu opens the status item's menu as a click does (pb-tray -demo -open, for screenshots).
func openMenu(ui backend) {
	b := ui.(*darwinBackend)
	b.onMain(func() {
		activateApp() // performClick: sends no mouse event for the monitor
		b.item.Send(sel("button")).Send(sel("performClick:"), objc.ID(0))
	})
}

func (b *darwinBackend) quit() {
	b.onMain(func() {
		app := objc.ID(objc.GetClass("NSApplication")).Send(sel("sharedApplication"))
		app.Send(sel("stop:"), objc.ID(0))
		// stop: takes effect after the next event; post one so run returns now.
		event := objc.ID(objc.GetClass("NSEvent")).Send(
			sel("otherEventWithType:location:modifierFlags:timestamp:windowNumber:context:subtype:data1:data2:"),
			uint64(15), nsPoint{}, uint64(0), float64(0), int64(0), objc.ID(0), int16(0), int64(0), int64(0))
		app.Send(sel("postEvent:atStart:"), event, true)
	})
}

type nsPoint struct{ X, Y float64 }

// blockLiteral is the head of an Objective-C block (Clang's Block_layout).
type blockLiteral struct {
	isa      uintptr
	flags    int32
	reserved int32
	invoke   uintptr
}

// callBlock calls a block AppKit handed us (a completion handler); objc.Block.Invoke only calls blocks made in Go.
func callBlock(block objc.Block, args ...uintptr) {
	literal := *(**blockLiteral)(unsafe.Pointer(&block))
	purego.SyscallN(literal.invoke, append([]uintptr{uintptr(block)}, args...)...)
}

type nsSize struct{ Width, Height float64 }

// setIcon shows the menu bar template image: macOS draws it in the menu bar's colour, dimming included.
func (b *darwinBackend) setIcon(icon tray.Icon) {
	if b.hasIcon && b.icon == icon {
		return
	}
	b.icon, b.hasIcon = icon, true
	var encoded bytes.Buffer
	_ = png.Encode(&encoded, tray.RenderMenuBar(icon))
	data := encoded.Bytes()
	nsdata := objc.ID(objc.GetClass("NSData")).Send(sel("dataWithBytes:length:"), unsafe.Pointer(&data[0]), uint64(len(data)))
	image := objc.ID(objc.GetClass("NSImage")).Send(selAlloc).Send(sel("initWithData:"), nsdata)
	image.Send(sel("setSize:"), nsSize{tray.MenuBarWidth / 2, tray.MenuBarHeight / 2})
	image.Send(sel("setTemplate:"), true)
	b.item.Send(sel("button")).Send(sel("setImage:"), image)
	image.Send(selRelease)
}

func (b *darwinBackend) show(menu tray.Menu) {
	text := menu.Text()
	b.onMain(func() {
		if text == b.last {
			return
		}
		b.last = text
		b.setIcon(menu.Icon)
		b.item.Send(sel("button")).Send(sel("setToolTip:"), nsstr(menu.Tooltip))
		root := b.buildMenu(menu.Items)
		b.item.Send(sel("setMenu:"), root)
		root.Send(selRelease)
	})
}

// buildMenu makes an NSMenu (+1 retained) of items; each actionable item carries its action ID (representedObject).
func (b *darwinBackend) buildMenu(items []tray.Item) objc.ID {
	menu := objc.ID(objc.GetClass("NSMenu")).Send(selAlloc).Send(selInit)
	menu.Send(sel("setAutoenablesItems:"), false)
	for _, item := range items {
		if item.Separator {
			menu.Send(selAddItem, objc.ID(objc.GetClass("NSMenuItem")).Send(sel("separatorItem")))
			continue
		}
		if item.Switch {
			entry := b.switchItem(item)
			menu.Send(selAddItem, entry)
			entry.Send(selRelease)
			continue
		}
		var action objc.SEL
		if item.ID != "" {
			action = selClicked
		}
		entry := objc.ID(objc.GetClass("NSMenuItem")).Send(selAlloc).Send(sel("initWithTitle:action:keyEquivalent:"),
			nsstr(item.Title), action, nsstr(item.Key))
		if item.ID != "" {
			entry.Send(selSetTarget, b.target)
			entry.Send(sel("setRepresentedObject:"), nsstr(item.ID))
		}
		entry.Send(sel("setEnabled:"), !item.Disabled && (item.ID != "" || len(item.Children) > 0))
		if item.Checkbox && item.Checked {
			entry.Send(sel("setState:"), int64(1))
		}
		if item.Tooltip != "" {
			entry.Send(sel("setToolTip:"), nsstr(item.Tooltip))
		}
		if len(item.Children) > 0 {
			submenu := b.buildMenu(item.Children)
			entry.Send(sel("setSubmenu:"), submenu)
			submenu.Send(selRelease)
		}
		menu.Send(selAddItem, entry)
		entry.Send(selRelease)
	}
	return menu
}

// switchItem is the connection row as Tailscale's menu bar app draws it: the app name with its status underneath and
// a native switch on the right, in a menu item with its own view (+1 retained). Built with
// setFrameSize/setFrameOrigin because the runtime call cannot pass an NSRect on every architecture.
func (b *darwinBackend) switchItem(item tray.Item) objc.ID {
	const width, height, margin, switchWidth, switchHeight = 260.0, 46.0, 14.0, 38.0, 22.0
	view := objc.ID(objc.GetClass("NSView")).Send(selAlloc).Send(selInit)
	view.Send(sel("setFrameSize:"), nsSize{width, height})
	view.Send(sel("setAutoresizingMask:"), uint64(2)) // NSViewWidthSizable: as wide as the menu
	label := func(text string, font, color objc.ID, y float64) {
		field := objc.ID(objc.GetClass("NSTextField")).Send(sel("labelWithString:"), nsstr(text))
		field.Send(sel("setFont:"), font)
		field.Send(sel("setTextColor:"), color)
		field.Send(sel("setFrameOrigin:"), nsPoint{margin, y})
		view.Send(sel("addSubview:"), field)
	}
	nsFont, nsColor := objc.ID(objc.GetClass("NSFont")), objc.ID(objc.GetClass("NSColor"))
	label(item.Title, nsFont.Send(sel("systemFontOfSize:weight:"), float64(13), float64(0.3)), nsColor.Send(sel("labelColor")), 24)
	label(item.Subtitle, nsFont.Send(sel("systemFontOfSize:"), float64(12)), nsColor.Send(sel("secondaryLabelColor")), 7)
	toggle := objc.ID(objc.GetClass("NSSwitch")).Send(selAlloc).Send(selInit)
	toggle.Send(sel("setFrameSize:"), nsSize{switchWidth, switchHeight})
	toggle.Send(sel("setFrameOrigin:"), nsPoint{width - margin - switchWidth, (height - switchHeight) / 2})
	toggle.Send(sel("setAutoresizingMask:"), uint64(1)) // NSViewMinXMargin: stays at the right edge of a wider menu
	state := int64(0)
	if item.Checked {
		state = 1
	}
	toggle.Send(sel("setState:"), state)
	toggle.Send(selSetTarget, b.target)
	toggle.Send(sel("setAction:"), selSwitched)
	toggle.Send(sel("setIdentifier:"), nsstr(item.ID))
	toggle.Send(sel("setAccessibilityLabel:"), nsstr(item.Title+" connection"))
	view.Send(sel("addSubview:"), toggle)
	toggle.Send(selRelease)
	entry := objc.ID(objc.GetClass("NSMenuItem")).Send(selAlloc).Send(selInit)
	entry.Send(sel("setView:"), view)
	view.Send(selRelease)
	return entry
}

// setupNotifications asks for permission to post. UNUserNotificationCenter needs an app bundle (Paperboat.app);
// a bare binary (a development run) has none and posts nothing.
func (b *darwinBackend) setupNotifications() {
	bundleID := gostr(objc.ID(objc.GetClass("NSBundle")).Send(sel("mainBundle")).Send(sel("bundleIdentifier")))
	center := objc.GetClass("UNUserNotificationCenter")
	if bundleID == "" || center == 0 {
		return
	}
	current := objc.ID(center).Send(sel("currentNotificationCenter"))
	current.Send(sel("setDelegate:"), b.target)
	done := objc.NewBlock(func(_ objc.Block, granted bool, failure objc.ID) {
		if !granted {
			log.Printf("Paperboat menu: notifications are not allowed: %s", gostr(failure.Send(sel("localizedDescription"))))
		}
	})
	current.Send(sel("requestAuthorizationWithOptions:completionHandler:"), uint64(1<<1|1<<2), done) // sound, alert
	notificationsReady = true
}

// notificationPosted logs a notification macOS refused (not allowed in System Settings, or no app bundle).
var notificationPosted = objc.NewBlock(func(_ objc.Block, failure objc.ID) {
	if failure != 0 {
		log.Printf("Paperboat menu: notification not shown: %s", gostr(failure.Send(sel("localizedDescription"))))
	}
})

func (b *darwinBackend) notify(n tray.Notification) {
	b.onMain(func() {
		if !notificationsReady {
			return
		}
		notificationCounter++
		// Unique across restarts: macOS replaces a delivered notification that has the same identifier.
		identifier := "paperboat-" + strconv.Itoa(os.Getpid()) + "-" + strconv.Itoa(notificationCounter)
		notificationActions.Store(identifier, n.Action)
		content := objc.ID(objc.GetClass("UNMutableNotificationContent")).Send(selAlloc).Send(selInit)
		content.Send(sel("setTitle:"), nsstr(n.Title))
		content.Send(sel("setBody:"), nsstr(n.Body))
		request := objc.ID(objc.GetClass("UNNotificationRequest")).Send(sel("requestWithIdentifier:content:trigger:"),
			nsstr(identifier), content, objc.ID(0))
		center := objc.ID(objc.GetClass("UNUserNotificationCenter")).Send(sel("currentNotificationCenter"))
		center.Send(sel("addNotificationRequest:withCompletionHandler:"), request, notificationPosted)
		content.Send(selRelease)
	})
}

// copy puts text on the general pasteboard as plain text (NSPasteboardTypeString is public.utf8-plain-text).
func (b *darwinBackend) copy(text string) error {
	b.onMain(func() {
		board := objc.ID(objc.GetClass("NSPasteboard")).Send(sel("generalPasteboard"))
		board.Send(sel("clearContents"))
		board.Send(sel("setString:forType:"), nsstr(text), nsstr("public.utf8-plain-text"))
	})
	return nil
}
