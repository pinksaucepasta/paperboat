// Command pb-tray is the Paperboat menu bar (macOS) and system tray (Windows, Linux) app. It draws the menu with
// the OS's own menu and status item; everything it shows and does comes from its child `pb __tray-feed`
// (internal/tray). Installed with pb and started at login; Quit ends only the app, never Paperboat itself.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/filelock"
	"github.com/pinksaucepasta/paperboat/cli/internal/processlaunch"
	"github.com/pinksaucepasta/paperboat/cli/internal/tray"
)

// backend is the OS's status item and menu. run blocks on the main thread until quit.
type backend interface {
	run(ready func())
	show(menu tray.Menu)
	notify(n tray.Notification)
	copy(text string) error
	quit()
}

// app connects a backend to the feed.
type app struct {
	ui    backend
	pb    string
	login bool
	// updated is passed to the first feed (pb __tray-feed --updated) after the app restarted for an update.
	updated bool
	mu      sync.Mutex
	feedIn  io.WriteCloser
	exit    chan struct{} // closed when the app is quitting
	once    sync.Once
	// restart is set when the feed reported a newly installed version: the app starts itself again on exit.
	restart bool
	done    chan struct{} // closed when supervise returned (its feed was waited for)
	showMu  sync.Mutex    // held from a click or a menu of the feed until the menu is handed to ui
	latch   tray.Latch
}

func main() {
	login := flag.Bool("login", false, "started by the login item: quit when Open at Login is off")
	updated := flag.Bool("updated", false, "started again by the app itself after an update: say it is done")
	demo := flag.String("demo", "", "show one of internal/tray's DemoNames instead of the live state (screenshots); list prints them")
	open := flag.Bool("open", false, "with -demo: open the menu (macOS; Windows and Linux open it with a click)")
	notify := flag.Bool("notify", false, "with -demo: post a sample notification")
	flag.Parse()
	log.SetFlags(log.LstdFlags | log.LUTC)
	if *demo != "" {
		runDemo(*demo, *open, *notify)
		return
	}
	release, err := singleInstance()
	if err != nil {
		log.Printf("Paperboat menu: %v", err)
		return // another copy runs for this account
	}
	defer func() { _ = release() }()
	logToFile()
	pb, err := pbPath()
	if err != nil {
		log.Fatalf("Paperboat menu: %v", err)
	}
	self, _ := os.Executable()
	started, _ := os.Stat(self)
	a := &app{pb: pb, login: *login, updated: *updated, exit: make(chan struct{}), done: make(chan struct{})}
	a.ui = newBackend(a.click)
	quitOnSignal(a.ui)
	a.ui.run(func() {
		go func() {
			defer close(a.done)
			a.supervise()
		}()
	})
	a.stop()
	select { // the feed is waited for, so a restarted app never leaves it behind as a zombie
	case <-a.done:
	case <-time.After(5 * time.Second):
	}
	if a.restart {
		waitReplaced(self, started)
		_ = release()
		relaunch()
	}
}

// waitReplaced waits (at most two minutes) until the app at path is not the one this process started from:
// paperboatd may report its new version before it has placed the new app.
func waitReplaced(path string, started os.FileInfo) {
	for deadline := time.Now().Add(2 * time.Minute); started != nil && time.Now().Before(deadline); {
		current, err := os.Stat(path)
		replaced := err == nil && !os.SameFile(current, started)
		// Once replaced, the same second lets the placement finish (the macOS bundle swap is two renames).
		//paperboat:allow-source-policy sleep owner=menubar reason=bounded-app-replacement-poll
		time.Sleep(time.Second)
		if replaced {
			return
		}
	}
}

// appDir is this account's folder for the app's lock and log.
func appDir() (string, error) {
	//paperboat:allow-source-policy raw-user-path owner=menubar reason=per-account-single-instance-lock
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir = filepath.Join(dir, "Paperboat")
	return dir, os.MkdirAll(dir, 0o700)
}

// logToFile sends the app's log (and its feed's errors) to menu.log in appDir, started afresh past 1 MiB: a login
// item's stderr goes nowhere.
func logToFile() {
	dir, err := appDir()
	if err != nil {
		return
	}
	path := filepath.Join(dir, "menu.log")
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if info, err := os.Stat(path); err == nil && info.Size() > 1<<20 {
		flags |= os.O_TRUNC
	}
	if file, err := os.OpenFile(path, flags, 0o600); err == nil {
		log.SetOutput(file)
	}
}

// runDemo shows a fixed state with no feed behind it, for the screenshot runs of every state.
func runDemo(name string, open, notify bool) {
	if name == "list" {
		for _, name := range tray.DemoNames {
			fmt.Println(name)
		}
		return
	}
	state, ok := tray.DemoStates()[name]
	if !ok {
		log.Fatalf("Paperboat menu: no demo state %q (one of %v)", name, tray.DemoNames)
	}
	var ui backend
	var latch tray.Latch
	var mu sync.Mutex
	show := func(state tray.State) {
		mu.Lock()
		defer mu.Unlock()
		ui.show(latch.Show(tray.Build(state)))
	}
	ui = newBackend(func(id string) {
		switch id {
		case tray.ActionQuit:
			ui.quit()
		case tray.ActionConnect, tray.ActionDisconnect: // the switch works, a moment slower than a click
			mu.Lock()
			defer mu.Unlock()
			request, menu := latch.Click(id == tray.ActionConnect)
			ui.show(menu)
			next := tray.DemoStates()[map[string]string{tray.ActionConnect: "connected", tray.ActionDisconnect: "disconnected"}[id]]
			next.Switch.Click = request.Click
			time.AfterFunc(2*time.Second, func() { show(next) })
		}
	})
	ui.run(func() {
		show(state)
		if notify {
			ui.notify(tray.Notification{Title: "2 files are waiting in your Inbox", Body: "From studio: build.log, report.pdf", Action: tray.ActionInbox})
		}
		if open {
			openMenu(ui)
		}
	})
}

// singleInstance holds a per-account lock for the app's lifetime: a second start (login item plus a click on the
// app) exits at once.
func singleInstance() (func() error, error) {
	dir, err := appDir()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	release, err := filelock.Lock(ctx, filepath.Join(dir, "menu.lock"))
	if err != nil {
		return nil, errors.New("the Paperboat menu is already running for this account")
	}
	return release, nil
}

func (a *app) stop() {
	a.once.Do(func() { close(a.exit) })
	a.mu.Lock()
	if a.feedIn != nil {
		_ = a.feedIn.Close()
	}
	a.mu.Unlock()
}

// supervise keeps one feed running: started again with backoff when it ends, until the app quits.
func (a *app) supervise() {
	wait := time.Second
	for {
		started := time.Now()
		err := a.runFeed()
		select {
		case <-a.exit:
			return
		default:
		}
		if err != nil {
			log.Printf("Paperboat menu: %v", err)
			a.ui.show(feedFailedMenu(err))
		}
		if time.Since(started) > time.Minute {
			wait = time.Second
		}
		select {
		case <-a.exit:
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, 30*time.Second)
	}
}

// feedFailedMenu is shown while pb cannot run its feed (a broken or missing install).
func feedFailedMenu(err error) tray.Menu {
	return tray.Menu{Icon: tray.IconAttention, Tooltip: "Paperboat: not available", Items: []tray.Item{
		{Title: "Paperboat isn't available", Disabled: true},
		{Title: firstLine(err.Error()), Disabled: true},
		{Separator: true},
		{ID: tray.ActionQuit, Title: "Quit Paperboat", Key: "q"},
	}}
}

func firstLine(text string) string {
	for i, r := range text {
		if r == '\n' || i > 120 {
			return text[:i]
		}
	}
	return text
}

// runFeed runs `pb __tray-feed` until it ends, drawing what it sends.
func (a *app) runFeed() error {
	args := []string{"__tray-feed"}
	if a.login {
		args = append(args, "--login")
	}
	if a.updated {
		args = append(args, "--updated")
	}
	command := exec.Command(a.pb, args...)
	processlaunch.ConfigureBackground(command)
	stdin, err := command.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr limitedBuffer
	command.Stderr = io.MultiWriter(&stderr, log.Writer()) // the failure line, and the app's log
	if err := command.Start(); err != nil {
		return fmt.Errorf("start %s: %w", a.pb, err)
	}
	a.showMu.Lock() // a click goes to this feed and its count, or to the one before it and is over with that
	a.latch.Reset()
	a.mu.Lock()
	a.feedIn = stdin
	a.mu.Unlock()
	a.showMu.Unlock()
	readErr := tray.Lines(stdout, a.handle)
	_ = stdin.Close()
	waitErr := command.Wait()
	a.login, a.updated = false, false // a feed started again is no longer the login's or the update's start
	if readErr != nil && !errors.Is(readErr, errQuit) {
		return readErr
	}
	if waitErr != nil && !errors.Is(readErr, errQuit) {
		if message := stderr.String(); message != "" {
			return fmt.Errorf("pb stopped: %s", lastLine(message))
		}
		return fmt.Errorf("pb stopped: %w", waitErr)
	}
	return nil
}

var errQuit = errors.New("quit")

func (a *app) handle(message tray.Message) error {
	switch {
	case message.Quit:
		a.stop()
		a.ui.quit()
		return errQuit
	case message.Restart:
		log.Printf("Paperboat menu: a new version is installed; starting it")
		a.restart = true
		a.stop()
		a.ui.quit()
		return errQuit
	}
	if message.Menu != nil {
		a.showMu.Lock()
		a.ui.show(a.latch.Show(*message.Menu))
		a.showMu.Unlock()
	}
	if message.Notify != nil {
		a.ui.notify(*message.Notify)
	}
	if message.Copy != "" {
		if err := a.ui.copy(message.Copy); err != nil {
			a.ui.notify(tray.Notification{Title: "Couldn't copy", Body: message.Copy})
		}
	}
	return nil
}

// click is a menu item or notification the user chose.
func (a *app) click(id string) {
	if id == tray.ActionQuit {
		a.ui.quit()
		return
	}
	request := tray.Request{Action: id}
	if id == tray.ActionConnect || id == tray.ActionDisconnect {
		a.showMu.Lock()
		defer a.showMu.Unlock() // until the request is written, so clicks reach the feed in their order
		var menu tray.Menu
		request, menu = a.latch.Click(id == tray.ActionConnect)
		a.ui.show(menu)
	}
	line, _ := json.Marshal(request)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.feedIn != nil {
		_, _ = a.feedIn.Write(append(line, '\n'))
	}
}

// limitedBuffer keeps the last 4 KiB the feed wrote to stderr, for the failure line.
type limitedBuffer struct {
	mu   sync.Mutex
	data []byte
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = append(b.data, p...)
	if len(b.data) > 4096 {
		b.data = b.data[len(b.data)-4096:]
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.data)
}

func lastLine(text string) string {
	end := len(text)
	for end > 0 && (text[end-1] == '\n' || text[end-1] == '\r') {
		end--
	}
	start := end
	for start > 0 && text[start-1] != '\n' {
		start--
	}
	return text[start:end]
}
