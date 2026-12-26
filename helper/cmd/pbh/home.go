package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/database"
	"github.com/pinksaucepasta/paperboat/helper/internal/selfupdate"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/relay/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/selector"
)

// Plain `pbh` on a machine that runs Paperboat opens this home screen: what runs, updates, problems, the way in and the settings.

const (
	homeApply    = "apply"
	homeParts    = "parts"
	homeUpdate   = "update"
	homeDoctor   = "doctor"
	homeLink     = "link"
	homeRestore  = "restore"
	homeSettings = "settings"
)

// installedHere says whether this machine runs a part of a Paperboat already, so there is nothing to set up.
func installedHere(dir string) bool {
	m, _ := containers.LoadMachine(dir)
	return containers.ServerInstalled(dir) || containers.PagesInstalled(dir) || nodeInstalled(dir) || database.Installed() || slices.Contains(m.Parts, installation.Watcher)
}

// homeView is what the home screen shows; the screen stays open while it is read again.
type homeView struct {
	server, backups bool
	file            *settings.File // nil on a node that was added with an install command
	unapplied       bool

	lock          sync.Mutex
	parts         []partState
	partsProblem  string
	latest        string // "" until the check for a new version ended
	latestProblem bool
}

type partState struct {
	name string
	up   bool
}

func (v *homeView) readParts(ctx context.Context, dir string) {
	found, err := componentContainers(dir, "")
	var parts []partState
	for _, name := range everyPart {
		if container, here := found[name]; here {
			parts = append(parts, partState{name, partRuns(ctx, name, container, execCommander, database.Running)})
		}
	}
	v.lock.Lock()
	defer v.lock.Unlock()
	v.parts, v.partsProblem = parts, ""
	if err != nil {
		v.partsProblem = sentence(err.Error())
	}
}

func (v *homeView) readLatest(ctx context.Context, dir string) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	feed, err := defaultFeed()
	latest := ""
	if err == nil {
		latest, err = wantedVersion(ctx, feed, dir)
	}
	v.lock.Lock()
	defer v.lock.Unlock()
	v.latest, v.latestProblem = latest, err != nil
}

func (v *homeView) partsLine() string {
	var down []string
	for _, part := range v.parts {
		if !part.up {
			down = append(down, part.name)
		}
	}
	switch {
	case v.partsProblem != "":
		return v.partsProblem
	case len(down) > 0:
		return "Not running: " + strings.Join(down, ", ")
	case len(v.parts) == 1:
		return "The " + v.parts[0].name + ", running"
	}
	return fmt.Sprintf("%d parts, all running", len(v.parts))
}

func (v *homeView) updateLine() string {
	switch {
	case v.latestProblem:
		return "Could not check for a new version"
	case v.latest == "":
		return "Checking for a new version"
	case selfupdate.Newer(v.latest, version):
		return "Version " + v.latest + " is out"
	}
	return "Up to date"
}

func (v *homeView) rows() []selector.Item {
	v.lock.Lock()
	defer v.lock.Unlock()
	var rows []selector.Item
	if v.unapplied {
		rows = append(rows, selector.Item{ID: homeApply, Title: "Apply the settings", Description: "Something in them is not in use yet", Action: true})
	}
	rows = append(rows,
		selector.Item{ID: homeParts, Title: "What runs here", Description: v.partsLine(), Search: "status logs restart " + strings.Join(everyPart, " ")},
		selector.Item{ID: homeUpdate, Title: "Update", Description: v.updateLine(), Search: "version upgrade"},
		selector.Item{ID: homeDoctor, Title: "Diagnostics", Description: "What is wrong and how to fix it", Search: "doctor check problem"})
	if v.server {
		rows = append(rows, selector.Item{ID: homeLink, Title: "Admin sign-in link", Description: "Works once, for when you are locked out", Search: "password login"})
	}
	if v.backups {
		rows = append(rows, selector.Item{ID: homeRestore, Title: "Go back in time", Description: "Take the database back to an earlier moment", Search: "backup restore"})
	}
	if v.file != nil {
		rows = append(rows, selector.Item{ID: homeSettings, Title: "Settings", Description: "DNS, email, files, backups and more", Search: "change configure " + settingsPath})
	}
	return rows
}

func loadHome(dir string) (*homeView, error) {
	v := &homeView{server: containers.ServerInstalled(dir)}
	file, err := settings.Load(settingsPath)
	if errors.Is(err, os.ErrNotExist) {
		return v, nil
	}
	if err != nil {
		return nil, commandError(err.Error())
	}
	v.file, v.unapplied = file, settingsUnapplied(dir, file.Text())
	v.backups = databaseIn(file) && !slices.Contains([]string{"", "none", "off"}, file.Get(installation.BackupSchedule))
	return v, nil
}

// placeName is what this machine is called on the home screen.
func placeName(dir string) string {
	if c, err := containers.LoadProxyConfig(dir); err == nil {
		return c.Domain
	}
	if c, err := selfhost.ReadConfig(dir); err == nil {
		return c.EndpointHost
	}
	name, _ := os.Hostname()
	return name
}

func brand(place string) string { return selector.Brand("Paperboat", "Version "+version, place) }

// home runs until it is left with Esc.
func home(ctx context.Context, dir string, out io.Writer) error {
	ask, selected := terminalAsker(ctx, out), ""
	ask.goesBack(true) // from everything this screen opens
	running, _ := os.Executable()
	started, _ := os.Stat(running)
	checked := &homeView{}
	latest := make(chan struct{})
	go func() { checked.readLatest(ctx, dir); close(latest) }()
	for {
		v, err := loadHome(dir)
		if err != nil {
			return err
		}
		v.readParts(ctx, dir)
		fresh := func() []selector.Item {
			select {
			case <-latest:
				v.lock.Lock()
				v.latest, v.latestProblem = checked.latest, checked.latestProblem
				v.lock.Unlock()
			default:
			}
			return v.rows()
		}
		place := placeName(dir)
		chosen, err := selector.Choose(selector.Options{Context: ctx, Header: brand(place), ShortHeader: "Paperboat " + version + " · " + place, Items: fresh(), Selected: selected, Output: out, Select: "open", Back: "quit",
			RefreshEvery: 2 * time.Second, Refresh: func(ctx context.Context) ([]selector.Item, error) { v.readParts(ctx, dir); return fresh(), nil }})
		if leftWithEsc(err) {
			return nil
		}
		if err != nil {
			return stopped(err)
		}
		selected = chosen.ID
		if err := ask.homeAction(ctx, dir, v, chosen.ID); errors.Is(err, errLeft) {
			return nil
		} else if err != nil && !leftWithEsc(err) {
			return stopped(err)
		}
		if now, err := os.Stat(running); err != nil || !os.SameFile(started, now) {
			return nil // an update replaced the pbh that runs here
		}
	}
}

func (a asker) homeAction(ctx context.Context, dir string, v *homeView, action string) error {
	switch action {
	case homeApply:
		if sure, err := a.sureToApply("Apply the settings?", nil); err != nil || !sure {
			return err
		}
		return a.applyHere(ctx)
	case homeParts:
		return a.partsMenu(ctx, dir, v)
	case homeUpdate:
		err := updateCommand(ctx, emptyFlags, a.out)
		signal.Reset(syscall.SIGHUP) // as after apply: this screen ends with its terminal
		if err != nil {
			return err
		}
		return goOn(ctx, a.out)
	case homeDoctor:
		if err := doctor(ctx, dir, a.out); err != nil { // what it found, not a failure of pbh
			fmt.Fprintln(a.out, sentence(err.Error()))
		}
		return goOn(ctx, a.out)
	case homeLink:
		if err := adminLink(ctx, adminLinkOptions{dir: dir}, a.out); err != nil {
			return err
		}
		return goOn(ctx, a.out)
	case homeRestore:
		moment, err := a.text("Which moment do you want to go back to?", "In this machine's time, such as "+time.Now().Add(-time.Hour).Format("2006-01-02 15:04")+".", "", func(text string) error {
			at, err := parseMoment(text, time.Now())
			if err == nil && at.IsZero() {
				return errors.New("write a date and a time")
			}
			return err
		})
		if err != nil {
			return err
		}
		if err := restoreCommand(ctx, restoreOptions{to: moment}, a.out); err != nil { // it asks once more
			return err
		}
		return goOn(ctx, a.out)
	case homeSettings:
		return a.settingsMenu(ctx, dir, v.file)
	}
	return errors.New("unknown home action")
}

// errLeft is Ctrl+C or a closed terminal where the screen waited for Enter: it ends the home screen, and nothing failed.
var errLeft = errors.New("left")

// goOn keeps what a command printed on the screen until Enter.
func goOn(ctx context.Context, out io.Writer) error {
	fmt.Fprint(out, "\n"+dim(out, "Press Enter to go back"))
	return awaitEnter(ctx)
}

func awaitEnter(ctx context.Context) error {
	if enter(ctx) != nil {
		return errLeft
	}
	return nil
}

// enter waits for the Enter key. It fails when the terminal is gone.
func enter(ctx context.Context) error {
	read := make(chan error, 1)
	go func() {
		_, err := bufio.NewReader(os.Stdin).ReadString('\n')
		read <- err
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-read:
		return err
	}
}

// followLogs shows new lines until Enter.
func followLogs(ctx context.Context, part, dir string, out io.Writer) error {
	fmt.Fprintln(out, dim(out, "Press Enter to stop"))
	following, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan error, 1)
	go func() { ended <- logsCommand(following, part, logsOptions{dir: dir, lines: 200, follow: true}, out) }()
	err := awaitEnter(ctx)
	stop()
	return errors.Join(err, <-ended)
}

func (a asker) partsMenu(ctx context.Context, dir string, v *homeView) error {
	const all = "all"
	for {
		rows := make([]selector.Item, 0, len(v.parts)+1)
		for _, part := range v.parts {
			rows = append(rows, selector.Item{ID: part.name, Title: strings.ToUpper(part.name[:1]) + part.name[1:], Description: map[bool]string{true: "Running", false: "Not running"}[part.up]})
		}
		name, err := a.choose("What runs here", v.partsProblem, "", append(rows, selector.Item{ID: all, Title: "Restart everything", Action: true}))
		if err != nil {
			return err
		}
		part, action, title := name, "restart", "Restart everything?"
		if name == all {
			part = ""
		} else if action, err = a.choose(strings.ToUpper(name[:1])+name[1:], "", "", []selector.Item{{ID: "logs", Title: "Logs", Description: "The last 200 lines"},
			{ID: "follow", Title: "Follow the logs", Description: "New lines as they come, until you press Enter"}, {ID: "restart", Title: "Restart"}}); leftWithEsc(err) {
			continue
		} else if err != nil {
			return err
		} else {
			title = "Restart the " + name + "?"
		}
		if action == "restart" {
			sure, err := a.choose(title, "It is away for a moment.", "no", yesOrNo("Restart", "Cancel"))
			if leftWithEsc(err) || err == nil && sure != "yes" {
				continue
			}
			if err != nil {
				return err
			}
			err = restartCommand(ctx, part, dir, a.out)
			if err != nil {
				return err
			}
		} else if action == "follow" {
			if err := followLogs(ctx, part, dir, a.out); err != nil {
				return err
			}
			continue
		} else if err := logsCommand(ctx, part, logsOptions{dir: dir, lines: 200}, a.out); err != nil {
			return err
		}
		if err := goOn(ctx, a.out); err != nil {
			return err
		}
		v.readParts(ctx, dir)
	}
}

// settingsMenu shows what most people set. Nothing is written before the owner applies or keeps the changes.
func (a asker) settingsMenu(ctx context.Context, dir string, file *settings.File) error {
	before := file.Text()
	selected, changed := "", []string(nil)
	about := "Other settings are only in " + settingsPath + "."
	if domain := file.Get("PAPERBOAT_DOMAIN"); domain != "" {
		about = "The domain " + domain + " cannot change. " + about
	}
	for {
		var rows []selector.Item
		if file.Text() != before {
			rows = append(rows, selector.Item{ID: homeApply, Title: "Apply the changes", Action: true})
		}
		for _, q := range questions {
			// The domain, region and node ID are fixed once installed.
			if q.id != "domain" && q.id != "region_name" && q.id != "region_id" && q.id != "node_id" && (q.here == nil || q.here(file)) {
				rows = append(rows, selector.Item{ID: q.id, Title: q.title, Description: q.shown(file)})
			}
		}
		others := otherSettings(file)
		if len(others) > 0 {
			rows = append(rows, selector.Item{ID: "others", Title: "Set by hand", Description: strings.Join(others, ", ")})
		}
		chosen, err := a.choose("Settings", about, selected, rows)
		if leftWithEsc(err) && file.Text() != before {
			chosen, err = a.choose("What about your changes?", "", homeApply, []selector.Item{{ID: homeApply, Title: "Apply them now"},
				{ID: saveOnly, Title: "Keep them for later", Description: "The home screen reminds you"}, {ID: "drop", Title: "Discard them"}})
			if leftWithEsc(err) {
				continue
			}
		}
		if err != nil {
			return err
		}
		selected = chosen
		switch chosen {
		case homeApply, saveOnly:
			if chosen == homeApply {
				if sure, err := a.sureToApply("Apply the changes?", changed); err != nil && !leftWithEsc(err) {
					return err
				} else if !sure {
					continue // nothing is written yet
				}
			}
			if err := file.Save(settingsPath); err != nil {
				return withMessage("the settings could not be written to "+settingsPath, err)
			}
			if chosen == saveOnly {
				return nil
			}
			return a.applyHere(ctx)
		case "drop":
			return nil
		case "others":
			fmt.Fprintf(a.out, "These settings are only in the file. Change them there, then choose Apply the settings here or run pbh apply.\n\n%s\n\n  %s\n", settingsPath, strings.Join(others, "\n  "))
			if err := goOn(ctx, a.out); err != nil {
				return err
			}
			continue
		}
		for _, q := range questions {
			// Another answer to where the parts run may need more: whatever is still open is asked too.
			if q.id == chosen || q.id != "domain" && q.id != "region_name" && q.id != "region_id" && q.id != "node_id" && (q.here == nil || q.here(file)) && q.answered != nil && !q.answered(file) {
				was := file.Text()
				if err := q.ask(a, ctx, file); err != nil && !leftWithEsc(err) {
					return err
				}
				if file.Text() != was && !slices.Contains(changed, q.title) {
					changed = append(changed, q.title)
				}
			}
		}
	}
}

// sureToApply names the changed settings; nil is not known.
func (a asker) sureToApply(title string, changed []string) (bool, error) {
	about := "It usually takes a few minutes. The server keeps answering."
	if len(changed) > 0 {
		about = "You changed: " + strings.Join(changed, ", ") + ". " + about
	}
	sure, err := a.choose(title, about, "yes", yesOrNo("Apply", "Not now"))
	return err == nil && sure == "yes", err
}

func (a asker) applyHere(ctx context.Context) error {
	err := applyOnScreen(ctx, a.out)
	signal.Reset(syscall.SIGHUP) // apply ignores a closed terminal, this screen ends with it
	if err != nil {
		return err
	}
	return goOn(ctx, a.out)
}

// askedSettings are the settings the questions of setup own, as names or beginnings of names.
var askedSettings = []string{installation.PartsHere, "PAPERBOAT_DOMAIN", installation.RegionName, installation.RegionID, installation.NodeID, installation.DNSPrefix, "PAPERBOAT_OPERATOR_EMAIL", databaseSetting, installation.StorageToS3Prefix, installation.Address,
	installation.DatabaseClients, backupPrefix, "PAPERBOAT_SMTP_", "PAPERBOAT_MAIL_FROM", installation.SupportEmail, installation.HTTPProxy, installation.HTTPSProxy}

// otherSettings are the names in the file that no row shows. Their values may be secrets and are never shown.
func otherSettings(file *settings.File) []string {
	var names []string
	for _, s := range file.All() {
		if !slices.ContainsFunc(askedSettings, func(begin string) bool { return strings.HasPrefix(s.Name, begin) }) {
			names = append(names, s.Name)
		}
	}
	return names
}

// The settings file as it was last applied, as a hash: it tells a changed file from one in use.
func appliedMark(dir string) string { return filepath.Join(dir, "settings.applied") }

func settingsHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func settingsUnapplied(dir, text string) bool {
	mark, err := os.ReadFile(appliedMark(dir))
	return err != nil || strings.TrimSpace(string(mark)) != settingsHash(text)
}

// applyCommand is `pbh apply`: it makes this machine what the settings file says, and remembers which file that was.
func applyCommand(ctx context.Context, o applyOptions, out io.Writer) error {
	before, readErr := os.ReadFile(settingsPath)
	if err := applySettings(ctx, o, out); err != nil {
		return err
	}
	if readErr != nil || os.Geteuid() != 0 || srcBool(o.src, "check") || srcBool(o.src, "no-service") || srcBool(o.src, "restoring") ||
		srcBool(o.src, "unattended") { // an update leaves some changes to a person
		return nil
	}
	if err := os.WriteFile(appliedMark(defaultState), []byte(settingsHash(string(before))+"\n"), 0o600); err != nil {
		return withMessage("Paperboat runs with these settings, but pbh could not note that in "+defaultState, err)
	}
	return nil
}
