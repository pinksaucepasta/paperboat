//go:build darwin

package main

import (
	"bytes"
	"image/png"
	"log"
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
	selTag, selSetTag             = sel("tag"), sel("setTag:")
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
	actions map[int]string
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
				b.mu.Lock()
				action := b.actions[int(objc.Send[int64](sender, selTag))]
				b.mu.Unlock()
				if action != "" {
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

// openMenu opens the status item's menu as a click does (pb-tray -demo -open, for screenshots).
func openMenu(ui backend) {
	b := ui.(*darwinBackend)
	b.onMain(func() { b.item.Send(sel("button")).Send(sel("performClick:"), objc.ID(0)) })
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
		actions := map[int]string{}
		root := b.buildMenu(menu.Items, actions)
		b.mu.Lock()
		b.actions = actions
		b.mu.Unlock()
		b.item.Send(sel("setMenu:"), root)
		root.Send(selRelease)
	})
}

// buildMenu makes an NSMenu (+1 retained) of items; each actionable item gets a tag that names its action.
func (b *darwinBackend) buildMenu(items []tray.Item, actions map[int]string) objc.ID {
	menu := objc.ID(objc.GetClass("NSMenu")).Send(selAlloc).Send(selInit)
	menu.Send(sel("setAutoenablesItems:"), false)
	for _, item := range items {
		if item.Separator {
			menu.Send(selAddItem, objc.ID(objc.GetClass("NSMenuItem")).Send(sel("separatorItem")))
			continue
		}
		var action objc.SEL
		if item.ID != "" {
			action = selClicked
		}
		entry := objc.ID(objc.GetClass("NSMenuItem")).Send(selAlloc).Send(sel("initWithTitle:action:keyEquivalent:"),
			nsstr(item.Title), action, nsstr(item.Key))
		if item.ID != "" {
			tag := len(actions) + 1
			actions[tag] = item.ID
			entry.Send(selSetTarget, b.target)
			entry.Send(selSetTag, int64(tag))
		}
		entry.Send(sel("setEnabled:"), !item.Disabled && (item.ID != "" || len(item.Children) > 0))
		if item.Checkbox && item.Checked {
			entry.Send(sel("setState:"), int64(1))
		}
		if item.Tooltip != "" {
			entry.Send(sel("setToolTip:"), nsstr(item.Tooltip))
		}
		if len(item.Children) > 0 {
			submenu := b.buildMenu(item.Children, actions)
			entry.Send(sel("setSubmenu:"), submenu)
			submenu.Send(selRelease)
		}
		menu.Send(selAddItem, entry)
		entry.Send(selRelease)
	}
	return menu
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
		identifier := "paperboat-" + strconv.Itoa(notificationCounter)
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
