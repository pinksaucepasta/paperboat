//go:build darwin

package main

import (
	"bytes"
	"image/png"
	"log"
	"os"
	"runtime"
	"slices"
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
	selSwitched, selState         = sel("paperboatSwitched:"), sel("state")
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
	menu    objc.ID     // the NSMenu, one for the app's lifetime
	items   []tray.Item // what it shows
	toggle  objc.ID     // the connection row's switch and status line, 0 without one
	status  objc.ID
	track   objc.ID     // the colour behind the switch on macOS 26, else 0
	clicks  chan string // to click, one at a time and in their order
	icon    tray.Icon
	hasIcon bool
}

func newBackend(click func(string)) backend {
	b := &darwinBackend{click: click, clicks: make(chan string, 64)}
	go func() {
		for action := range b.clicks {
			b.click(action)
		}
	}()
	return b
}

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
	b.menu = objc.ID(objc.GetClass("NSMenu")).Send(selAlloc).Send(selInit)
	b.menu.Send(sel("setAutoenablesItems:"), false)
	b.item.Send(sel("setMenu:"), b.menu)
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
				if action := gostr(sender.Send(sel("representedObject"))); action != "" {
					b.clicks <- action
				}
			}},
			{Cmd: selSwitched, Fn: func(_ objc.ID, _ objc.SEL, sender objc.ID) { // it sends what it now shows
				on := objc.Send[int64](sender, selState) == 1
				b.setSwitch(on, false) // the colour behind it follows at once
				b.clicks <- tray.SwitchAction(on)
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
						b.clicks <- action.(string)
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

// show changes the menu in place: an open one stays open, with its highlighted row and its open submenu.
func (b *darwinBackend) show(menu tray.Menu) {
	b.onMain(func() {
		b.setIcon(menu.Icon)
		b.item.Send(sel("button")).Send(sel("setToolTip:"), nsstr(menu.Tooltip))
		b.sync(b.menu, b.items, menu.Items)
		b.items = menu.Items
	})
}

// sync turns an NSMenu that shows the rows shown into one that shows next.
func (b *darwinBackend) sync(menu objc.ID, shown, next []tray.Item) {
	kept := tray.Kept(shown, next)
	for i := len(shown) - 1; i >= 0; i-- {
		if !slices.Contains(kept, i) {
			if shown[i].Switch {
				b.toggle, b.status, b.track = 0, 0, 0
			}
			menu.Send(sel("removeItemAtIndex:"), int64(i))
		}
	}
	for j, item := range next {
		if i := kept[j]; i >= 0 {
			if !item.Separator {
				b.change(menu.Send(sel("itemAtIndex:"), int64(j)), shown[i], item)
			}
			continue
		}
		entry := b.newItem(item)
		menu.Send(sel("insertItem:atIndex:"), entry, int64(j))
		entry.Send(selRelease)
	}
}

// newItem makes an NSMenuItem (+1 retained).
func (b *darwinBackend) newItem(item tray.Item) objc.ID {
	if item.Separator {
		return objc.ID(objc.GetClass("NSMenuItem")).Send(sel("separatorItem")).Send(sel("retain"))
	}
	if item.Switch {
		return b.switchItem(item)
	}
	entry := objc.ID(objc.GetClass("NSMenuItem")).Send(selAlloc).Send(sel("initWithTitle:action:keyEquivalent:"),
		nsstr(""), objc.SEL(0), nsstr(item.Key))
	if item.ID != "" {
		entry.Send(selSetTarget, b.target)
		entry.Send(sel("setAction:"), selClicked)
	}
	if len(item.Children) > 0 {
		submenu := objc.ID(objc.GetClass("NSMenu")).Send(selAlloc).Send(selInit)
		submenu.Send(sel("setAutoenablesItems:"), false)
		entry.Send(sel("setSubmenu:"), submenu)
		submenu.Send(selRelease)
	}
	b.change(entry, tray.Item{}, item)
	return entry
}

// change gives an item its new content.
func (b *darwinBackend) change(entry objc.ID, shown, item tray.Item) {
	if item.Switch {
		if item.Subtitle != shown.Subtitle {
			b.status.Send(sel("setStringValue:"), nsstr(item.Subtitle))
			b.status.Send(sel("sizeToFit"))
		}
		b.setSwitch(item.Checked, true)
		return
	}
	if item.Title != shown.Title {
		entry.Send(sel("setTitle:"), nsstr(item.Title))
	}
	if item.Tooltip != shown.Tooltip {
		entry.Send(sel("setToolTip:"), nsstr(item.Tooltip))
	}
	entry.Send(sel("setRepresentedObject:"), nsstr(item.ID))
	entry.Send(sel("setEnabled:"), !item.Disabled && (item.ID != "" || len(item.Children) > 0))
	entry.Send(sel("setState:"), boolState(item.Checkbox && item.Checked))
	if len(item.Children) > 0 {
		b.sync(entry.Send(sel("submenu")), shown.Children, item.Children)
	}
}

// boolState is an NSControlStateValue.
func boolState(on bool) int64 {
	if on {
		return 1
	}
	return 0
}

// The connection row's metrics, those of a native menu: a menu item's title field starts 14 pt in and a separator ends
// 16 pt before the row's right edge.
const rowWidth, rowHeight, rowLeading, rowTrailing = 260.0, 35.0, 14.0, 16.0

// switchItem is the connection row, in a menu item with its own view (+1 retained): the app name, its status
// underneath and the system's switch. Built with setFrameSize/setFrameOrigin because the runtime call cannot pass an
// NSRect on every architecture.
func (b *darwinBackend) switchItem(item tray.Item) objc.ID {
	view := objc.ID(objc.GetClass("NSView")).Send(selAlloc).Send(selInit)
	view.Send(sel("setFrameSize:"), nsSize{rowWidth, rowHeight})
	view.Send(sel("setAutoresizingMask:"), uint64(2)) // NSViewWidthSizable: as wide as the menu
	label := func(text string, font, color objc.ID, y float64) objc.ID {
		field := objc.ID(objc.GetClass("NSTextField")).Send(sel("labelWithString:"), nsstr(text))
		field.Send(sel("setFont:"), font)
		field.Send(sel("setTextColor:"), color)
		field.Send(sel("setFrameOrigin:"), nsPoint{rowLeading, y})
		view.Send(sel("addSubview:"), field)
		return field
	}
	nsFont, nsColor := objc.ID(objc.GetClass("NSFont")), objc.ID(objc.GetClass("NSColor"))
	label(item.Title, nsFont.Send(sel("systemFontOfSize:weight:"), float64(13), float64(0.3)), nsColor.Send(sel("labelColor")), 17)
	b.status = label(item.Subtitle, nsFont.Send(sel("systemFontOfSize:"), float64(12)), nsColor.Send(sel("secondaryLabelColor")), 2)
	b.toggle = objc.ID(objc.GetClass("NSSwitch")).Send(selAlloc).Send(selInit)
	size := objc.Send[nsSize](b.toggle, sel("fittingSize"))
	origin := nsPoint{rowWidth - rowTrailing - size.Width, (rowHeight - size.Height) / 2}
	// The app is not active while its menu is open, and macOS 26 then draws the track of a switch that is on as a
	// see-through grey. A fill in the accent colour behind it keeps it coloured. Older macOS draws it coloured itself.
	b.track = 0
	if objc.GetClass("NSGlassEffectView") != 0 {
		b.track = objc.ID(objc.GetClass("NSBox")).Send(selAlloc).Send(selInit)
		b.track.Send(sel("setBoxType:"), uint64(4))       // NSBoxCustom
		b.track.Send(sel("setTitlePosition:"), uint64(0)) // NSNoTitle
		b.track.Send(sel("setBorderWidth:"), float64(0))
		b.track.Send(sel("setCornerRadius:"), size.Height/2)
		b.track.Send(sel("setFillColor:"), nsColor.Send(sel("controlAccentColor")))
		b.place(view, b.track, size, origin)
	}
	b.place(view, b.toggle, size, origin)
	b.setSwitch(item.Checked, false)
	b.toggle.Send(selSetTarget, b.target)
	b.toggle.Send(sel("setAction:"), selSwitched)
	b.toggle.Send(sel("setAccessibilityLabel:"), nsstr(item.Title+" connection"))
	entry := objc.ID(objc.GetClass("NSMenuItem")).Send(selAlloc).Send(selInit)
	entry.Send(sel("setView:"), view)
	view.Send(selRelease)
	return entry
}

// place puts control (+1 retained, released here) into the row, staying at the right edge of a wider menu.
func (b *darwinBackend) place(row, control objc.ID, size nsSize, origin nsPoint) {
	control.Send(sel("setFrameSize:"), size)
	control.Send(sel("setFrameOrigin:"), origin)
	control.Send(sel("setAutoresizingMask:"), uint64(1)) // NSViewMinXMargin
	row.Send(sel("addSubview:"), control)
	control.Send(selRelease)
}

// setSwitch shows the switch on or off, sliding it when animated.
func (b *darwinBackend) setSwitch(on, animated bool) {
	if b.track != 0 {
		b.track.Send(sel("setHidden:"), !on)
	}
	if objc.Send[int64](b.toggle, selState) == boolState(on) {
		return
	}
	target := b.toggle
	if animated {
		target = target.Send(sel("animator"))
	}
	target.Send(sel("setState:"), boolState(on))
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
