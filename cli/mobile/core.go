//go:build linux

// Package mobile is the Go core of the Paperboat app, bound with gomobile (Java package cloud.paperboat.core).
//
// The device is a signed-in cli identity: it signs in with the device-code flow without becoming a machine, opens
// terminals and private connections to machines over the peer network, and sends files. The layer contract with the
// Kotlin side is in mobile/CONTRACT.md.
package mobile

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/controlbackoff"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/privatedomain"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/capver"
	"github.com/pinksaucepasta/paperboat/shared/maintenance"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// Platform is implemented in Kotlin. Secrets live in the Android Keystore-backed store; Event lines go to the Dart
// event stream as they are; terminal bytes go straight to the native terminal model (never through Dart).
type Platform interface {
	// SecretGet returns "" and no error when the secret does not exist.
	SecretGet(ref string) (string, error)
	SecretSet(ref, value string) error
	SecretDelete(ref string) error
	Event(json string)
	TerminalOutput(handle string, data []byte)
	TerminalReset(handle string)
	// TerminalHistory replaces the terminal with one made from data, which holds older output too (terminal_history.go).
	TerminalHistory(handle string, data []byte)
	// Interfaces lists the network interfaces as JSON (interfaces.go): Android denies Go's own listing to apps.
	Interfaces() (string, error)
	// OpenFile opens a file of a picked folder by the uri SendFiles got for it and returns its descriptor, which Go closes.
	OpenFile(uri string) (int, error)
}

// Core is the one process-wide Paperboat client. Kotlin keeps a single instance for the app's lifetime.
type Core struct {
	dataDir string
	// slot is the current account's slot (accounts.go): the core works only in it, and reopens to use another.
	slot   string
	issuer string
	// buildIssuer is the build's server; customServer: issuer is another, chosen on the sign-in screen (server.go).
	buildIssuer  string
	customServer bool
	deviceName   string
	platform     Platform
	store        config.ProfileStore
	http         *http.Client
	reportsVia   http.RoundTripper // error reports to the account's own server: apart from http, whose brake and maintenance watch act on what the app asked for
	tls          *tls.Config       // peer relays and control plane: TLS 1.3 only, like the daemon (daemoncmd/main.go:283-290)

	lifetime context.Context
	stop     context.CancelFunc

	mu        sync.Mutex
	session   *session // nil when signed out
	signIn    *pendingSignIn
	terminals map[string]*terminal
	transfers map[string]*transfer
	live      liveTransfers // what is moving now, for the "transfers" event (files_live.go)
	downloads chan struct{} // slots for Inbox downloads running at once (files_remote.go)
	// sends and phoneSends are the places of sends running at once, to machines and to phones (files.go).
	sends, phoneSends chan struct{}
	// downloading is the bytes of the running Inbox downloads, held against the free space each new one needs.
	downloading int64
	vpn         *vpnStack
	inventory   inventory
	names       *sshnames.Checker               // which machines have a name under the other domains, on this network (domains.go)
	proofs      map[string]*privatedomain.Proof // server and domain: what public DNS says of the other domains (domains.go)
	ca          *splitdns.CA                    // this device's root, once it was needed (localCA)
	dns         []string                        // the underlying network's DNS servers, for forwarding
	// privateDNS is the hostname Android's Private DNS is set to on the underlying network (strict mode), or "": Android
	// then sends every query to it over TLS and none to the VPN, so machine names cannot resolve (AOSP
	// DnsManager.java). The VPN state says so, on or off.
	privateDNS string
	exitState  string // the exit node's state last told to the app (exit.go)
	// network and networkInterface are the device's default network last reported (Android Network.getNetworkHandle,
	// 0 for none) and its interface: when either moves, terminals reconnect (NetworkChanged). lastNetwork is the last
	// non-zero handle: another one is another network, so the peer engines rebind even behind the same interface.
	network          int64
	networkInterface string
	lastNetwork      int64
	failing          map[string]failureStreak // area -> the failure already reported for its current streak
	// receiveFailure is the last failed collection of files sent to this device, as inbox.list shows it ("" once one
	// starts again): receiving runs in the background, so nothing else would show it.
	receiveFailure string
	// maintenance is what the server says while it is under maintenance, nil while it is not (maintenance.go).
	maintenance       *maintenanceState
	maintenanceAsking bool
	brake             *controlbackoff.Transport
	// signingOut is set while signOut stops and wipes: no call may load the saved sign-in into a new session then.
	signingOut bool
	// updateRequired: the server refused this app version; the app says so until it is updated.
	updateRequired bool
	// olderNotice is what olderServer found at olderAsked.
	olderNotice string
	olderAsked  time.Time
	// device is what the app runs on (SetDevice), reported to the server with each session opened.
	device atomic.Pointer[api.AppDevice]
	push   atomic.Pointer[api.AppDevice] // the last push address being reported (wake.go)
	// pushAsked and pushAgain space out asking the app to register for push again (askForPushAddress); under mu.
	pushAsked int
	pushAgain time.Time
	told      atomic.Pointer[string] // the terminals the app was last told of (tellTerminals)
	// background: the app is not on screen (app.foreground), so sessions hold no account long poll.
	background atomic.Bool
	// eventsAfter, when set, is the account events loop's clock for its delays; tests use it.
	eventsAfter func(time.Duration) <-chan time.Time

	scopes    atomic.Uint64 // hands out inventory generations: one per session and per workspace switch
	switching sync.Mutex    // one workspace switch at a time (workspace.go)
	vpnMu     sync.Mutex    // StopVPN and the stack rebuild of a switch, one at a time (vpn.go)
	// filesMu orders the session's saved files (workspace choice, pinned domain): written only while their session is
	// current, removed by sign-out, so a late write never brings one back. Held without c.mu across the file I/O.
	filesMu sync.Mutex
}

// New opens the core over the app's private files directory. serverURL is the build's configured Paperboat API
// address; deviceName labels this device in the console ("Pixel 9").
func New(dataDir, serverURL, deviceName string, platform Platform) (*Core, error) {
	if platform == nil || !filepath.IsAbs(dataDir) {
		return nil, errors.New("the app storage could not be opened")
	}
	build, err := serverAddress(serverURL)
	if err != nil {
		return nil, errors.New("this build has no valid Paperboat server address")
	}
	slot, err := currentSlot(dataDir)
	if err == nil {
		err = os.MkdirAll(filepath.Join(slotDir(dataDir, slot), "profiles"), 0o700)
	}
	if err != nil {
		return nil, fmt.Errorf("the app storage could not be prepared: %w", err)
	}
	removeEmptySlots(dataDir, platform, slot)
	// A signed-in account stays on its own server; an empty slot signs in to the server chosen last, else the build's.
	issuer := build
	if account, ok := loadSlot(dataDir, platform, slot); ok {
		issuer = account.issuer
	} else if chosen, err := os.ReadFile(filepath.Join(dataDir, serverFile)); err == nil {
		if chosenIssuer, err := serverAddress(string(chosen)); err == nil {
			issuer = chosenIssuer
		}
	}
	lifetime, stop := context.WithCancel(context.Background())
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: rootsWith(androidUserCAs())}
	c := &Core{
		names:   new(sshnames.Checker),
		proofs:  map[string]*privatedomain.Proof{},
		dataDir: dataDir, slot: slot, issuer: issuer, buildIssuer: build, customServer: issuer != build, deviceName: strings.TrimSpace(deviceName),
		platform: platform, store: slotStore(dataDir, platform, slot),
		tls:        tlsConfig,
		http:       &http.Client{Timeout: 60 * time.Second, Transport: capver.Transport(&http.Transport{TLSClientConfig: tlsConfig.Clone(), Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 15 * time.Second})}, // capver: signed peer configs then carry the home relay (shared/peernetwork/capver.go:26)
		reportsVia: &http.Transport{TLSClientConfig: tlsConfig.Clone(), Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true, IdleConnTimeout: 30 * time.Second},
		lifetime:   lifetime, stop: stop,
		terminals: map[string]*terminal{}, transfers: map[string]*transfer{}, downloads: make(chan struct{}, maxDownloads),
		sends: make(chan struct{}, maxSends), phoneSends: make(chan struct{}, 1),
	}
	if c.deviceName == "" {
		c.deviceName = "Android phone"
	}
	if server, err := url.Parse(issuer); err == nil {
		c.http.Transport = c.serverTransport(c.http.Transport, server.Host)
	}
	_ = inbox.RemoveStaleStaging(c.inboxDir(), staleStaging) // downloads a killed app left half-written; never blocks start
	useInterfacesFrom(platform)
	c.decideReports()
	if path, _ := lastCrash.Swap("").(string); path != "" {
		reportCrash(errorreport.Current(), path)
	}
	c.startDiagnostics()
	return c, nil
}

// SetDevice says what the app runs on ("Google Pixel 6a", "16", "1.4.0"): the console shows it on the device's page.
// Called once, right after New.
func (c *Core) SetDevice(model, osVersion, appVersion string) {
	c.device.Store(&api.AppDevice{Model: model, OSVersion: osVersion, AppVersion: appVersion})
}

// Call runs one JSON method of the contract and returns its JSON result. Errors are JSON {"code","message"} so the
// Kotlin side can hand Dart a stable code and a sentence it shows as is (shown: the failed step and a reference).
func (c *Core) Call(method, argsJSON string) (string, error) {
	var args map[string]any
	if argsJSON != "" {
		if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
			return "", encodeError(failure("invalid_request", "The app sent a request Paperboat could not read. Update the app.", err))
		}
	}
	handler, ok := c.methods()[method]
	if !ok {
		return "", encodeError(failure("invalid_request", "This app version asked for something the core does not know. Update the app.", nil))
	}
	result, err := handler(arguments(args))
	area, _, _ := strings.Cut(method, ".")
	if err != nil {
		c.observe(err)
		return "", c.encode(area, err)
	}
	c.succeeded(area)
	if result == nil {
		return "null", nil
	}
	out, err := json.Marshal(result)
	if err != nil {
		return "", encodeError(failure("internal", "Paperboat could not answer the app. Restart the app.", err))
	}
	return string(out), nil
}

type handler func(arguments) (any, error)

func (c *Core) methods() map[string]handler {
	return map[string]handler{
		"core.state":            c.state,
		"server.set":            c.serverSet,
		"signIn.start":          c.signInStart,
		"signIn.wait":           c.signInWait,
		"signIn.cancel":         c.signInCancel,
		"signOut":               c.signOut,
		"accounts.list":         c.accountsList,
		"account.switch":        c.accountSwitch,
		"reporting.set":         c.reportingSet,
		"reporting.event":       c.reportingEvent,
		"machines.list":         c.listMachines,
		"machine.setDeviceType": c.setDeviceType,
		"machine.rename":        c.renameMachine,
		"service.wake":          c.wakeService,
		"services.list":         c.servicesList,
		"exit.list":             c.exitList, // exit.go
		"exit.set":              c.exitSet,
		"vpn.routes":            c.vpnRoutes,
		"workspaces.list":       c.workspacesList,
		"workspace.set":         c.workspaceSet,
		"app.foreground":        c.appForeground, // account_events.go
		"terminal.sessions":     c.terminalSessions,
		"terminals.list":        c.terminalsList,
		"terminals.details":     c.terminalsDetails,
		"tunnels.list":          c.tunnelsList,
		"console.url":           c.consoleURL,
		"server.features":       c.serverFeatures, // lists.go
		"usage.get":             c.usageGet,       // usage.go
		"terminal.open":         c.terminalOpen,
		"terminal.reconnect": func(a arguments) (any, error) {
			return nil, c.withTerminal(a.str("handle"), func(t *terminal) error { t.reconnectNow(); return nil })
		},
		"terminal.close":         c.terminalClose,
		"terminal.end":           c.terminalEnd,
		"terminal.theme":         c.terminalTheme,
		"terminal.setTheme":      c.terminalSetTheme,
		"account.hideEmail":      c.accountHideEmail,
		"account.setHideEmail":   c.accountSetHideEmail,
		"phones.list":            c.phonesList, // files_phones.go
		"files.cancel":           c.transferCancel,
		"files.retry":            c.transferRetry,
		"inbox.list":             c.inboxList,
		"inbox.delete":           c.inboxDelete,
		"inbox.folder":           c.inboxFolder,
		"inbox.path":             c.inboxPath,
		"machines.inbox":         c.machineInbox,
		"machines.inboxFolder":   c.machineInboxFolder,
		"machines.inboxDownload": c.machineInboxDownload,
		"machines.inboxDelete":   c.machineInboxDelete,
		"machines.inboxSend":     c.machineInboxSend,
		"files.keepers":          c.filesKeepers,
		"machines.inboxShare":    c.machineInboxShare,
		"files.shareRules":       c.shareRules,
		"teamInbox.requests":     c.teamInboxRequests,
		"teamInbox.decide":       c.teamInboxDecide,
		"teamInbox.transfers":    c.teamInboxTransfers,
		"teamInbox.files":        c.teamInboxFiles,
		"teamInbox.cancel":       c.teamInboxCancel,
		"files.transferMode":     c.filesTransferMode,
		"files.setTransferMode":  c.filesSetTransferMode,
		"vpn.state":              func(arguments) (any, error) { return c.vpnState(), nil },
		"ca.info":                c.caInfo,
		"report.send":            c.reportSend, // diagnostics.go
		"about.info":             c.aboutInfo,
		"device.rename":          c.deviceRename,
		"push.key":               c.pushKey, // wake.go
		"push.address":           c.pushAddress,
		"push.wake":              c.pushWake,
		"terminal.notices":       c.terminalNotices, // terminal_notices.go
	}
}

// state is what the app shows first. start: its screen has just opened, so it also hears what went on without it.
func (c *Core) state(a arguments) (any, error) {
	c.mu.Lock()
	updateRequired := c.updateRequired
	c.mu.Unlock()
	out := map[string]any{"signedIn": false, "vpn": c.vpnState(), "serverUrl": c.issuer, "customServer": c.customServer,
		"localDomains":   c.inventory.localDomains(), // the names the app may open over plain http (browser.open)
		"updateRequired": updateRequired, "errorReports": !reportsOff.Load(), "reportsAllowed": reportsAllowed.Load(), "reportsToServer": reportsToServer()}
	if s, err := c.currentSession(); err == nil {
		out["signedIn"] = true
		out["account"] = s.account()
		w, _ := s.selected()
		out["workspace"] = map[string]any{"id": w.ID, "name": w.Name, "kind": w.Kind}
	}
	if start, _ := a["start"].(bool); start {
		if notice := c.takeUnfinished(); notice != "" {
			out["notice"] = notice
		}
		c.tellFailed()
	}
	return out, nil
}

// Close stops every terminal, transfer and the VPN. Kotlin calls it when the process ends.
func (c *Core) Close() {
	c.stopDiagnostics()
	c.StopVPN()
	c.mu.Lock()
	s := c.session
	c.session = nil
	c.mu.Unlock()
	c.stop()
	if s != nil {
		s.close()
	}
}

// StartErrorReporting sends the core's failures to the build's GlitchTip project ("mobile"), through the same
// errorreport path as pb: one event per failure streak, no traces, sanitized events (errorreport.go sanitize).
// Kotlin calls it once before New with the build-time DSN; an empty DSN (a local build) reports nothing.
// The flood state lives in dataDir, so a crash-looping app still sends one event per streak. Nothing is sent while
// the person has turned error reports off (reporting.set, kept in dataDir so the VPN starting without the app obeys
// it too), nor before New has decided where they go (decideReports). A Go panic
// ends the process, so the runtime writes it to dataDir; the next New reports it, or drops it by the same rule.
func StartErrorReporting(dsn, release, dataDir string) {
	if strings.TrimSpace(dsn) == "" || errorreport.Current() != nil || !filepath.IsAbs(dataDir) {
		return
	}
	// The reporter is built on and then held off: built off, it could never be turned on.
	for key, value := range map[string]string{"PB_TELEMETRY": "on", "PB_SENTRY_DSN": dsn, "PB_SENTRY_RELEASE": release, "PB_SENTRY_TRACES_SAMPLE_RATE": "0",
		"PB_SENTRY_METRICS_ENABLED": "false", config.EnvConfigPath: filepath.Join(dataDir, "reporting-config.json")} { // ApplyChoice reads a config; the app has none
		_ = os.Setenv(key, value)
	}
	reporter := errorreport.FromEnvironment()
	reporter.PersistFloodState(filepath.Join(dataDir, "error-report-flood.json"))
	errorreport.UseServer("")
	errorreport.Install(reporter)
	_, err := os.Stat(filepath.Join(dataDir, reportsOffFile))
	reportsOff.Store(err == nil)
	applyReporting()
	lastCrash.Store(filepath.Join(dataDir, crashFile))
}

const (
	reportsOffFile = "error-reports-off"
	crashFile      = "crash.txt"
	maxCrashOutput = 256 << 10 // the crashed goroutine comes first; the rest of a dump is not read
)

// reportsOff: the person turned error reports off. reportsAllowed: they may go to us at all. reportsServer: the account's
// own server they go to instead, or "" (decideReports decides both; until then nothing is sent). lastCrash is the crash
// file of the previous run until New has dealt with it.
var (
	reportsOff, reportsAllowed atomic.Bool
	reportsServer              atomic.Pointer[string]
	lastCrash                  atomic.Value
)

func reportsToServer() bool { s := reportsServer.Load(); return s != nil && *s != "" }

// reporting is read by report too: no support reference of the phone that finds nothing.
func reporting() bool { return (reportsAllowed.Load() || reportsToServer()) && !reportsOff.Load() }

func applyReporting() {
	value := "off"
	if reporting() {
		value = "on"
	}
	_ = os.Setenv("PB_TELEMETRY", value)
	errorreport.Current().ApplyChoice() // the reporter's own gate: off drops what is queued, and its tick keeps it off
}

// decideReports is the one place that decides where this phone's reports, the core's and the app's, go. To us only
// while at least one account is signed in and every one is on the build's own server: a slot that cannot be read may be
// an account elsewhere, and an open sign-in to another server counts as one. The account in use on a server of its own
// reports to that server, whatever the other accounts are on.
func (c *Core) decideReports() {
	allowed := !c.customServer && onlyOwnServer(c.dataDir, c.platform, c.buildIssuer)
	server := ""
	if account, ok := loadSlot(c.dataDir, c.platform, c.slot); c.customServer && ok && account.issuer == c.issuer {
		server = c.issuer
	}
	was, wasServer := reportsAllowed.Swap(allowed), reportsServer.Swap(&server)
	changed := was != allowed || wasServer != nil && *wasServer != server || wasServer == nil && server != ""
	if changed {
		_ = os.Setenv("PB_TELEMETRY", "off") // the reporter's tick must not find the new server with the old choice
	}
	errorreport.UseServer(server)
	errorreport.UseServerAccess(errorreport.ServerAccess{Sign: c.signReport, Transport: c.reportsVia})
	if changed {
		applyReporting()
		c.emit("reports", map[string]any{"allowed": allowed, "toServer": server != ""})
	}
}

// signReport signs a report for the account's own server with this phone's sign-in there.
func (c *Core) signReport(_ context.Context, server string, request *http.Request, _ []byte) error {
	if server != c.issuer {
		return errors.New("the account in use is on another server")
	}
	source := (&auth.Source{Store: c.store, Issuer: c.issuer}).WithContext(c.lifetime)
	c.mu.Lock()
	if c.session != nil {
		source = c.session.source
	}
	c.mu.Unlock()
	credential, err := source.Credential()
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+credential.AccessToken)
	return nil
}

// reportingEvent reports an error of the app's own code ({type, file, function, line, reference}) to the account's own
// server. With Paperboat's the app sends its errors itself.
func (c *Core) reportingEvent(a arguments) (any, error) {
	if reportsToServer() && reporting() {
		line, _ := a["line"].(float64)
		errorreport.Current().CaptureApp(c.lifetime, a.str("reference"), a.str("type"), a.str("file"), a.str("function"), int(line))
	}
	return nil, nil
}

// ReportsAllowed is decideReports' answer, for Kotlin.
func (c *Core) ReportsAllowed() bool { return reportsAllowed.Load() }

// reportCrash sends the crash the previous run left in path, then has the runtime write the next one there
// (debug.SetCrashOutput covers a panic in any goroutine, and fatal runtime errors).
func reportCrash(reporter *errorreport.Reporter, path string) {
	if f, err := os.Open(path); err == nil {
		out, _ := io.ReadAll(io.LimitReader(f, maxCrashOutput))
		_ = f.Close()
		if frames := errorreport.CrashFrames(out); len(frames) > 0 && reporting() {
			reporter.CaptureCrash(context.Background(), "paperboat-mobile", frames)
		}
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return
	}
	defer f.Close() // SetCrashOutput keeps its own duplicate
	_ = debug.SetCrashOutput(f, debug.CrashOptions{})
}

// reportingSet turns error reports on or off ({on: bool}) for the core, as the app's Settings switch does for its own.
func (c *Core) reportingSet(a arguments) (any, error) {
	on, ok := a["on"].(bool)
	if !ok {
		return nil, failure("invalid_request", "The app sent a request Paperboat could not read. Update the app.", nil)
	}
	path := filepath.Join(c.dataDir, reportsOffFile)
	var err error
	if on {
		if err = os.Remove(path); errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	} else {
		err = os.WriteFile(path, nil, 0o600)
	}
	reportsOff.Store(!on)
	// Now, even when saving the choice failed: the person asked for it. The app sends its choice at every start: a core
	// the VPN opened at boot may not have read the accounts yet.
	c.decideReports()
	applyReporting()
	if err != nil {
		return nil, failure("internal", "Paperboat could not save the error reports choice; it applies until the app restarts.", err)
	}
	return map[string]any{"on": on}, nil
}

// report records a failure that reached the user, once per streak: the same failure in the same area is not sent
// again until a call in that area succeeds (a retry loop on a dead network is one event, not one per tap). The
// reporter's flood guard still bounds everything else. Outcomes the user caused or must act on (denied, expired,
// signed out, not allowed) are not failures of the app and are not sent.
func (c *Core) report(area string, err error) (reference string, sent bool) {
	var u *userError
	userCode := ""
	if errors.As(err, &u) {
		switch u.code {
		case "cancelled", "access_denied", api.WaitingForApprovalCode, maintenance.Code, "expired", "signed_out", "forbidden", "not_found", "refused", "busy", "reconnecting", "closed", "invalid_request",
			"machine_offline", "machine_update_required", "file_too_large", "conflict", "update_required", companySignInCode:
			c.keepForBugreport(area, u.code, err)
			return "", false
		}
		userCode = u.code
	}
	if !reporting() { // the server has its own reference in its log; one of the phone's would find nothing
		c.keepForBugreport(area, userCode, err)
		return supportref.FromError(err), false
	}
	c.mu.Lock()
	if c.failing == nil {
		c.failing = map[string]failureStreak{}
	}
	previous, streak := c.failing[area]
	c.mu.Unlock()
	if streak && previous.code == userCode {
		return previous.reference, false
	}
	operation, code := "session", "unexpected_failure"
	switch area {
	case "signIn", "signOut":
		operation, code = "login", "command_failed"
	case "machines", "phones":
		operation, code = "machine", "command_failed"
	case "terminal":
		operation, code = "terminal", "terminal_session_failed"
	case "files", "inbox", "teamInbox":
		operation, code = "send", "file_transfer_failed"
	case "vpn", "vpn_listing", "ca":
		operation, code = "access", "native_private_failed"
	}
	// The person is shown this reference, so the report must exist even for an expected fault (a timeout, a reset): the
	// setup path sends those too. A failure carrying the server's reference is already on the server, so it keeps the
	// ordinary path; either way the report is filed under that reference (errorreport.ProjectFault), one on both sides.
	capture := errorreport.Current().CaptureSetupFailure
	if supportref.FromError(err) != "" {
		capture = errorreport.Current().CaptureFailure
	}
	fault := capture(c.lifetime, "paperboat-mobile", operation, "command", code, err)
	c.mu.Lock()
	c.failing[area] = failureStreak{code: userCode, reference: fault.SupportReference}
	c.mu.Unlock()
	return fault.SupportReference, true
}

// keepForBugreport notes a shown failure that is not sent, so that a problem report the person makes has it. It stays on
// the phone until then.
func (c *Core) keepForBugreport(area, code string, err error) {
	recorder := c.diagnosticsRecorder()
	if recorder == nil || code == "cancelled" {
		return
	}
	fault := errorreport.ProjectFault(c.lifetime, "paperboat-mobile", "session", "command", "command_failed", err)
	fields := map[string]string{"component": "paperboat-mobile", "operation": "shown", "stage": area, "cause": fault.Cause, "error_type": fault.ErrorType, "source_function": "Core.report"}
	if code != "" {
		fields["code"] = code
	}
	_ = recorder.RecordWithSupportReference("app", "shown_failure", "warning", supportref.FromError(err), fields)
}

// NoteFailure keeps an ordinary refusal the app saw for a problem report, without sending it: code is a fixed word.
func (c *Core) NoteFailure(area, code string) {
	c.keepForBugreport(area, code, errors.New(code))
}

// observe acts on what a failed call says about the whole app: the server no longer accepts this app version (said
// once), or it refused the sign-in, which is
// then confirmed by renewing it (revoked: auth.go).
func (c *Core) observe(err error) {
	var u *userError
	if errors.As(err, &u) && u.code == "update_required" {
		c.mu.Lock()
		first := !c.updateRequired
		c.updateRequired = true
		c.mu.Unlock()
		if first {
			c.emit("update", map[string]any{"message": updateText})
		}
	}
	// A 401, or a request the brake held back after one (controlbackoff), which carries no response.
	if errors.Is(err, api.ErrUnauthenticated) {
		c.confirmSignedOut()
	}
}

// succeeded ends an area's failure streak: the next failure there is a new one, with its own report and reference.
func (c *Core) succeeded(area string) {
	c.mu.Lock()
	delete(c.failing, area)
	c.mu.Unlock()
}

// failureStreak is the failure reported for an area's current streak and the support reference it was sent with.
type failureStreak struct{ code, reference string }

// shown is err as the screen shows it: a sentence naming the step that failed and, unless the user caused it, a
// support reference that finds the report (the server's for a refusal, else the one this failure was reported with).
func (c *Core) shown(area string, err error) *userError {
	var u *userError
	if errors.As(err, &u) {
		copied := *u
		u = &copied
	} else {
		u = &userError{code: "internal", message: stepName(area) + " failed. Try again.", cause: err}
	}
	// Whatever step it refused, it is the app's state: that is said, and the app is told again in case it just opened.
	var refused *api.APIError
	if errors.As(u, &refused) && refused.Code == maintenance.Code {
		u.code, u.message, u.reference = maintenance.Code, maintenanceSentence, ""
		c.emitMaintenance()
		return u
	}
	if errors.As(u, &refused) && refused.Code == api.TeamSSORequiredCode {
		team, _ := refused.Details["team_id"].(string)
		if s, err := c.currentSession(); err == nil {
			if selected, _ := s.selected(); selected.ID == team {
				team = selected.Name
			}
		}
		u.code, u.message, u.reference = companySignInCode, "Your company sign-in for "+cmp.Or(team, "a team")+" has run out.", ""
		c.emit("data.changed", map[string]any{"kinds": []string{"workspaces"}})
		return u
	}
	if api.OlderServerMayCause(u) {
		if notice := c.olderServer(); notice != "" {
			u.message = strings.TrimSuffix(u.message, ".") + ". " + notice
		}
	}
	if reference, _ := c.report(area, u); u.reference == "" { // user outcomes get none: they are not reported
		u.reference = reference
	}
	return u
}

// PlatformFailure reports a failure on the Android side of a method call (an exception Kotlin did not expect) and
// returns it encoded like every core error, {"code","message","reference"}: the sentence names the step and the
// reference it was reported with. detail is the exception type only: never a file name or other content.
func (c *Core) PlatformFailure(method, detail string) string {
	area, _, _ := strings.Cut(method, ".")
	return c.encode(area, errors.New("android "+method+": "+detail)).Error()
}

// encode is shown, encoded for the platform channel.
func (c *Core) encode(area string, err error) error { return encodeError(c.shown(area, err)) }

// stepName names an area's step for a failure that carries no sentence of its own.
func stepName(area string) string {
	switch area {
	case "signIn":
		return "Signing in"
	case "signOut":
		return "Signing out"
	case "machines", "machine_services":
		return "Loading your machines"
	case "terminal":
		return "Opening the terminal"
	case "phones":
		return "Loading your app machines"
	case "files":
		return "Sending the files"
	case "inbox":
		return "Reading the Inbox"
	case "teamInbox":
		return "Loading your file requests and transfers"
	case "vpn":
		return "Starting the VPN"
	case "ca":
		return "Setting up the certificate"
	case "terminals":
		return "Listing terminals"
	case "tunnels":
		return "Listing tunnels"
	case "console":
		return "Finding the web console"
	case "usage", "usage_billing", "usage_traffic":
		return "Loading usage"
	case "workspaces":
		return "Loading your workspaces"
	case "workspace":
		return "Switching workspaces"
	}
	return "Paperboat"
}

// carrier is how the native runtime reaches machineID now, the same shared selection pb uses (direct, relay or wss:
// tunnel.NativeTransport.PathTo), so the UI can show it; "" with no session or while no path is active.
func (c *Core) carrier(machineID string) string {
	c.mu.Lock()
	s := c.session
	c.mu.Unlock()
	if s == nil {
		return ""
	}
	return s.tunnel.NativeTransport().PathTo(machineID)
}

// unreachable is the error for a native connection to a machine that failed. It names the last path tried (direct,
// relay or wss), and shown adds the support reference.
func unreachable(s *session, machineID, alias, then string, err error) error {
	return connectFailure(s.tunnel.NativeTransport(), machineID, "Paperboat could not connect to "+alias, then, err)
}

// connectFailure is what failed and then what to do, with the path that broke when one can be named.
func connectFailure(native tunnel.NativeTransport, machineID, what, then string, err error) error {
	if why := pathFailure(native, machineID, err); why != "" {
		what += ": " + why
	}
	return failure("network", what+". "+then, err)
}

// pathError reports whether a native connection failed for want of a working path (the dial's peer_connect stage, or
// the network itself). An authorization or policy refusal is not one, so it names no path.
func pathError(err error) bool {
	if stage := errorStage(err); stage != "" {
		return stage == "peer_connect"
	}
	var network net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network)
}

// errorStage is the first stage err's chain names; "" when none does. The terminal tunnel wraps every native failure
// in an error whose own stage is "unknown", which must not hide the stage of the failure inside it.
func errorStage(err error) string {
	if staged, ok := err.(interface{ DiagnosticStage() string }); ok && staged.DiagnosticStage() != "unknown" {
		return staged.DiagnosticStage()
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() error }:
		return errorStage(wrapped.Unwrap())
	case interface{ Unwrap() []error }:
		for _, inner := range wrapped.Unwrap() {
			if stage := errorStage(inner); stage != "" {
				return stage
			}
		}
	}
	return ""
}

// pathFailure names what is known to have failed for machineID: the carrier still in use when there is one (the machine
// stopped answering on it), or that the machine itself reported no relay. The relay status of this device describes the
// machine last dialed, not this one, so it is never used; "" when err is no path failure or nothing is known.
func pathFailure(native tunnel.NativeTransport, machineID string, err error) string {
	if !pathError(err) {
		return ""
	}
	switch native.PathTo(machineID) {
	case "direct":
		return "the direct connection dropped"
	case "relay":
		return "the relay connection dropped"
	case "wss":
		return "the relay connection over HTTPS (WSS, port 443) dropped"
	}
	if native.NoRelay[machineID] { // the machine's own signed entry: it never reported a relay, whatever this device reached
		return "the machine has not connected to Paperboat's relay, so it may be offline or its network blocks it"
	}
	return ""
}

// emit sends one event to Dart. Events never carry secrets or terminal bytes.
func (c *Core) emit(kind string, fields map[string]any) {
	fields["type"] = kind
	line, err := json.Marshal(fields)
	if err == nil {
		c.platform.Event(string(line))
	}
}

// userError is an error Dart shows as is: code is stable, message names the step that failed and what to do, and
// reference finds the failure in support's reports.
type userError struct {
	code      string
	message   string
	reference string
	cause     error
}

func (e *userError) Error() string { return e.message }

// text is the sentence for the screen, with its support reference.
func (e *userError) text() string {
	if e.reference == "" {
		return e.message
	}
	return strings.TrimSuffix(e.message, ".") + ". Support reference: " + e.reference + "."
}
func (e *userError) Unwrap() error { return e.cause }

// DiagnosticSupportReference is the server's reference this failure was given, if any (supportref.Carrier).
func (e *userError) DiagnosticSupportReference() string {
	if e == nil {
		return ""
	}
	return e.reference
}

func failure(code, message string, cause error) error {
	return &userError{code: code, message: message, cause: cause}
}

func encodeError(err error) error {
	var u *userError
	if !errors.As(err, &u) {
		u = &userError{code: "internal", message: "Something went wrong in Paperboat. Try again.", cause: err}
	}
	// reference is the support reference the sentence names, as a field: Dart never parses it out of the sentence.
	line, _ := json.Marshal(map[string]string{"code": u.code, "message": u.text(), "reference": u.reference})
	return errors.New(string(line))
}

// arguments reads the JSON object Dart sent.
type arguments map[string]any

func (a arguments) str(key string) string {
	value, _ := a[key].(string)
	return strings.TrimSpace(value)
}

func (a arguments) integer(key string) int64 {
	switch value := a[key].(type) {
	case float64:
		return int64(value)
	case json.Number:
		n, _ := value.Int64()
		return n
	}
	return 0
}
