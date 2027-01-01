//go:build linux

package appcore

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"golang.org/x/net/dns/dnsmessage"
	"tailscale.com/net/netmon"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/networkmonitor"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

func TestDeviceAddressKeepsTheLaptopSlot(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"127.100.1.1", "100.127.1.1", true},
		{"127.100.127.254", "100.127.127.254", true},
		{"127.100.0.1", "", false},   // the laptop gateway is not a machine
		{"127.100.128.5", "", false}, // agentless block
		{"127.101.1.1", "", false},
		{"10.0.0.1", "", false},
		{"", "", false},
	} {
		got, ok := deviceAddress(tc.in)
		if ok != tc.ok || (ok && got.String() != tc.want) {
			t.Errorf("deviceAddress(%q) = %v, %v; want %q, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

type fakePlatform struct {
	events     []string
	interfaces string // JSON as the app sends it; empty lists this host's own interfaces
}

func (f *fakePlatform) SecretGet(string) (string, error) { return "", nil }
func (f *fakePlatform) SecretSet(string, string) error   { return nil }
func (f *fakePlatform) SecretDelete(string) error        { return nil }
func (f *fakePlatform) Event(line string)                { f.events = append(f.events, line) }
func (f *fakePlatform) TerminalOutput(string, []byte)    {}
func (f *fakePlatform) TerminalReset(string)             {}
func (f *fakePlatform) TerminalHistory(string, []byte)   {}
func (f *fakePlatform) OpenFile(path string) (int, error) {
	return syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
}
func (f *fakePlatform) Interfaces() (string, error) {
	if f.interfaces != "" {
		return f.interfaces, nil
	}
	var out []networkmonitor.InterfaceJSON
	list, err := net.Interfaces()
	for _, nif := range list {
		it := networkmonitor.InterfaceJSON{Name: nif.Name, Index: nif.Index, MTU: nif.MTU, Up: nif.Flags&net.FlagUp != 0, Loopback: nif.Flags&net.FlagLoopback != 0}
		addrs, _ := nif.Addrs()
		for _, a := range addrs {
			if prefix, err := netip.ParsePrefix(a.String()); err == nil {
				it.Addrs = append(it.Addrs, struct {
					IP        string `json:"ip"`
					PrefixLen int    `json:"prefixLen"`
				}{prefix.Addr().String(), prefix.Bits()})
			}
		}
		out = append(out, it)
	}
	raw, _ := json.Marshal(out)
	return string(raw), err
}

// Android denies net.Interfaces to apps: the core must take the app's list, or machines on the same Wi-Fi cannot reach
// the device.
func TestAndroidInterfacesReachThePeerTransport(t *testing.T) {
	platform := &fakePlatform{interfaces: `[{"name":"wlan0","index":30,"mtu":1500,"up":true,"broadcast":true,"multicast":true,
		"addrs":[{"ip":"192.0.2.50","prefixLen":24},{"ip":"fe80::1%wlan0","prefixLen":64},{"ip":"bogus","prefixLen":8}]},{"name":"","addrs":[]}]`}
	c, err := New(t.TempDir(), "https://api.example.test", "Test device", platform)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var seen []string
	if err := netmon.ForeachInterfaceAddress(func(nif netmon.Interface, prefix netip.Prefix) {
		seen = append(seen, nif.Name+" "+prefix.String())
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"wlan0 192.0.2.50/24", "wlan0 fe80::1/128"}; !slices.Equal(seen, want) {
		t.Fatalf("netmon saw %q; want %q from the app's list", seen, want)
	}
}

func testCore(t *testing.T) *Core {
	t.Helper()
	c, err := New(t.TempDir(), "https://api.example.test", "Test device", &fakePlatform{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	c.inventory.set(0, []api.UserMachine{
		{ID: "mch_1", Alias: "Homelab", State: "online", Online: true, NetworkApproved: true, AssignedIP: "127.100.1.7"},
		{ID: "mch_2", Alias: "old", State: "revoked", AssignedIP: "127.100.1.8"},
		{ID: "mch_3", Alias: "twin", State: "online", AssignedIP: "127.100.1.9"},
		{ID: "mch_4", Alias: "Twin", State: "online", AssignedIP: "127.100.1.10"},
	}, []api.MachineServicesMachine{
		{MachineID: "mch_1", Alias: "Homelab", Services: []api.MachineServicePort{{Port: 8000}, {Port: 9000}}, ExpiresAt: time.Now().Add(time.Hour),
			PortNames: []api.PortName{{Name: "photos", Port: 8000}, {Name: "photos", Port: 9000}}, FrontDesks: []wire.WorkspaceFrontDesk{{FrontDesk: api.FrontDesk{Port: 9000}}}},
		{MachineID: "mch_3", Services: []api.MachineServicePort{{Port: 22}}}, // an ambiguous name gets no routes
	}, "example.test.")
	return c
}

func query(t *testing.T, name string, kind dnsmessage.Type) []byte {
	t.Helper()
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 42, RecursionDesired: true})
	if err := b.StartQuestions(); err != nil {
		t.Fatal(err)
	}
	if err := b.Question(dnsmessage.Question{Name: dnsmessage.MustNewName(name), Type: kind, Class: dnsmessage.ClassINET}); err != nil {
		t.Fatal(err)
	}
	out, err := b.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func parseAnswer(t *testing.T, msg []byte) (dnsmessage.RCode, []netip.Addr) {
	t.Helper()
	var p dnsmessage.Parser
	h, err := p.Start(msg)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.SkipAllQuestions(); err != nil {
		t.Fatal(err)
	}
	var addrs []netip.Addr
	for {
		rh, err := p.AnswerHeader()
		if err != nil {
			break
		}
		if rh.Type != dnsmessage.TypeA {
			_ = p.SkipAnswer()
			continue
		}
		a, err := p.AResource()
		if err != nil {
			t.Fatal(err)
		}
		addrs = append(addrs, netip.AddrFrom4(a.A))
	}
	return h.RCode, addrs
}

func TestLocalNamesAnswerMachineOrGateway(t *testing.T) {
	c := testCore(t)
	d := &resolverDNS{core: c, lastRefresh: time.Now()} // no refresh: no session in tests
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		kind dnsmessage.Type
		code dnsmessage.RCode
		want string
	}{
		{"homelab.example.test.", dnsmessage.TypeA, dnsmessage.RCodeSuccess, "100.127.1.7"},
		{"HomeLab.Example.Test.", dnsmessage.TypeA, dnsmessage.RCodeSuccess, "100.127.1.7"},
		{"8096.homelab.example.test.", dnsmessage.TypeA, dnsmessage.RCodeSuccess, "100.127.0.1"},
		{"example.test.", dnsmessage.TypeA, dnsmessage.RCodeSuccess, "100.127.0.1"},
		{"homelab.example.test.", dnsmessage.TypeAAAA, dnsmessage.RCodeSuccess, ""},
		{"old.example.test.", dnsmessage.TypeA, dnsmessage.RCodeNameError, ""},
		{"nobody.example.test.", dnsmessage.TypeA, dnsmessage.RCodeNameError, ""},
		{"twin.example.test.", dnsmessage.TypeA, dnsmessage.RCodeNameError, ""},  // two machines share it: answer neither
		{"elsewhere.test.", dnsmessage.TypeA, dnsmessage.RCodeServerFailure, ""}, // no upstream known
	} {
		code, addrs := parseAnswer(t, d.answer(ctx, query(t, tc.name, tc.kind), "udp"))
		got := ""
		if len(addrs) == 1 {
			got = addrs[0].String()
		}
		if code != tc.code || got != tc.want || len(addrs) > 1 {
			t.Errorf("%s %v: code %v addrs %v; want %v %q", tc.name, tc.kind, code, addrs, tc.code, tc.want)
		}
	}
}

func TestHelloServerNameReadsSNIAndKeepsBytes(t *testing.T) {
	client, server := net.Pipe()
	go func() {
		_ = tls.Client(client, &tls.Config{ServerName: "homelab.example.test", InsecureSkipVerify: true}).Handshake() //nolint:gosec // test
		_ = client.Close()
	}()
	var seen bytes.Buffer
	_ = server.SetReadDeadline(time.Now().Add(5 * time.Second))
	name := helloServerName(teeReader{server, &seen})
	_ = server.Close()
	if name != "homelab.example.test" {
		t.Fatalf("server name = %q", name)
	}
	if seen.Len() < 5 || seen.Bytes()[0] != 0x16 { // a TLS handshake record, kept for the replay
		t.Fatalf("hello bytes not kept: %d", seen.Len())
	}
}

type teeReader struct {
	conn net.Conn
	out  *bytes.Buffer
}

func (r teeReader) Read(p []byte) (int, error) {
	n, err := r.conn.Read(p)
	r.out.Write(p[:n])
	return n, err
}

func TestAPIFailureNeverShowsServerCodes(t *testing.T) {
	err := apiFailure("Paperboat could not load your machines", &api.APIError{Status: 401, Code: "invalid_token"})
	var u *userError
	if !asUserError(err, &u) || u.code != "signed_out" {
		t.Fatalf("401 = %v", err)
	}
	err = apiFailure("Paperboat could not load your machines", &api.APIError{Status: 500, Code: "internal_error"})
	if !asUserError(err, &u) || u.code != "server" || bytes.Contains([]byte(u.message), []byte("internal_error")) {
		t.Fatalf("500 = %v", err)
	}
}

func asUserError(err error, target **userError) bool {
	u, ok := err.(*userError)
	*target = u
	return ok
}

func TestCallReturnsStableErrorJSON(t *testing.T) {
	c := testCore(t)
	_, err := c.Call("no.such.method", "{}")
	if err == nil || !bytes.Contains([]byte(err.Error()), []byte(`"code":"invalid_request"`)) {
		t.Fatalf("error = %v", err)
	}
	out, err := c.Call("core.state", "")
	if err != nil || !bytes.Contains([]byte(out), []byte(`"signedIn":false`)) {
		t.Fatalf("state = %s, %v", out, err)
	}
}

func TestLocalDomainIsValidatedAndPinned(t *testing.T) {
	c := testCore(t)
	for _, bad := range []string{"", "com", "co.uk", "*.example.test", "203.0.113.1", "https://example.test"} {
		if got := c.pinDomain(c.session, bad); got != "" || c.pinnedDomain() != "" {
			t.Fatalf("pinDomain(%q) = %q, pinned %q; want refused", bad, got, c.pinnedDomain())
		}
	}
	if got := c.pinDomain(c.session, "Boats.Example.Test."); got != "boats.example.test" || c.pinnedDomain() != got {
		t.Fatalf("pinDomain = %q, pinned %q", got, c.pinnedDomain())
	}
	if _, err := c.signOut(nil); err != nil {
		t.Fatal(err)
	}
	if c.pinnedDomain() != "" {
		t.Fatal("sign-out kept the pinned domain")
	}
}

func TestFlowGuardCapsMachineAndRemembersRefusals(t *testing.T) {
	g := newFlowGuard()
	for i := range maxMachineFlows {
		if !g.admit("mch_1") {
			t.Fatalf("flow %d refused under the cap", i)
		}
	}
	if g.admit("mch_1") {
		t.Fatal("flow over the per-machine cap admitted")
	}
	if !g.admit("mch_2") {
		t.Fatal("another machine's flow refused")
	}
	g.done("mch_1")
	if !g.admit("mch_1") {
		t.Fatal("slot not handed back by done")
	}
	g.refuse("mch_2", 22)
	if !g.refused("mch_2", 22) || g.refused("mch_2", 23) {
		t.Fatal("refusal not remembered for exactly its port inside refusalMemory")
	}
}

// One failure, one reference: the server's reference is the one shown and reported.
func TestServerReferenceIsTheOneShownAndReported(t *testing.T) {
	c := testCore(t)
	server := supportref.New()
	var faults []errorreport.Fault
	t.Cleanup(errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) { faults = append(faults, f) }))
	refused := failure("network", "Paperboat could not start sign-in. Check the connection and try again.", &api.APIError{Status: 400, Code: "invalid_request", SupportReference: server})
	// With reports off (before a sign-in or on another server), the server's reference is still in the server's log.
	if quiet := c.shown("signIn", refused); quiet.reference != server || len(faults) != 0 {
		t.Fatalf("reports off: shown %q, %d reported; want the server's %q and none", quiet.reference, len(faults), server)
	}
	allowReports(t)
	shown := c.shown("signIn", refused)
	if shown.reference != server {
		t.Fatalf("shown reference %q, want the server's %q", shown.reference, server)
	}
	if len(faults) != 1 || faults[0].SupportReference != server {
		t.Fatalf("reported faults %+v, want one under the server's %q", faults, server)
	}
	// Dart reads the reference as a field, never out of the sentence; the sentence is unchanged.
	var encoded struct{ Code, Message, Reference string }
	if err := json.Unmarshal([]byte(encodeError(shown).Error()), &encoded); err != nil || encoded.Reference != server || encoded.Message != shown.text() {
		t.Fatalf("encoded %+v (%v), want reference %q and the shown sentence", encoded, err, server)
	}
	// An unexpected Android exception comes back encoded the same way, its reference a field equal to the sentence's.
	var platform struct{ Code, Message, Reference string }
	if err := json.Unmarshal([]byte(c.PlatformFailure("files.pick", "IllegalStateException")), &platform); err != nil || platform.Code != "internal" ||
		!supportref.Valid(platform.Reference) || !strings.HasSuffix(platform.Message, "Support reference: "+platform.Reference+".") {
		t.Fatalf("platform failure %+v (%v)", platform, err)
	}
	var none struct{ Reference *string }
	if err := json.Unmarshal([]byte(encodeError(failure("invalid_request", "Choose a file.", nil)).Error()), &none); err != nil || none.Reference == nil || *none.Reference != "" {
		t.Fatalf("a failure without a reference must encode an empty reference: %v", err)
	}
}

// Every failure the screen shows names its step and, unless the user caused it, carries the support reference that
// finds it: the server's for a refusal, else the one it was reported with.
func TestShownErrorsNameTheStepAndCarryAReference(t *testing.T) {
	c := testCore(t)
	allowReports(t)
	unexpected := c.shown("terminal", syscall.EIO)
	if !strings.HasPrefix(unexpected.text(), "Opening the terminal failed.") || !strings.Contains(unexpected.text(), "Support reference: support_") {
		t.Fatalf("unexpected failure: %q", unexpected.text())
	}
	if again := c.shown("terminal", syscall.EIO); again.reference != unexpected.reference {
		t.Fatalf("the same failure in one streak changed reference: %q then %q", unexpected.reference, again.reference)
	}
	server := c.shown("files", apiFailure("Paperboat could not prepare the send", &api.APIError{Status: 500, SupportReference: "support_server1"}))
	if !strings.HasPrefix(server.text(), "Paperboat could not prepare the send.") || !strings.HasSuffix(server.text(), "Support reference: support_server1.") {
		t.Fatalf("server failure: %q", server.text())
	}
	refused := c.shown("files", apiFailure("Paperboat could not send", &api.APIError{Status: 403, Message: "Files are off for this machine.", SupportReference: "support_server2"}))
	if !strings.Contains(refused.text(), "Files are off for this machine.") || !strings.Contains(refused.text(), "support_server2") {
		t.Fatalf("refusal: %q", refused.text())
	}
	// A native connection that failed claims nothing about this device's relay: that status describes another machine.
	native := c.shown("terminal", connectFailure(relaysUnusable, "m_box", "Paperboat could not connect to box", "It retries when the network is back.", syscall.ETIMEDOUT))
	if !strings.HasPrefix(native.text(), "Paperboat could not connect to box. It retries when the network is back.") || !strings.Contains(native.text(), "Support reference: support_") {
		t.Fatalf("native connection failure: %q", native.text())
	}
	c.succeeded("terminal")
	if fresh := c.shown("terminal", syscall.EIO); fresh.reference == unexpected.reference {
		t.Fatal("a failure after a success reused the earlier failure's reference")
	}
	for _, status := range []int{401, 404, 429} {
		if u := c.shown("files", apiFailure("Paperboat could not send", &api.APIError{Status: status, SupportReference: "support_client"})); u.reference != "" {
			t.Fatalf("status %d (the user's outcome) carries reference %q", status, u.reference)
		}
	}
	if own := c.shown("files", failure("invalid_request", "Choose at least one file to send.", nil)); own.text() != "Choose at least one file to send." {
		t.Fatalf("a user outcome got a reference: %q", own.text())
	}
	_, err := c.Call("terminal.open", `{"machineId":""}`)
	if err == nil || strings.Contains(err.Error(), "Something went wrong") {
		t.Fatalf("a failed call: %v", err)
	}
}

type sentEvents struct {
	mu     sync.Mutex
	events []*sentry.Event
}

func (s *sentEvents) Configure(sentry.ClientOptions) {}
func (s *sentEvents) SendEvent(e *sentry.Event) {
	s.mu.Lock()
	s.events = append(s.events, e)
	s.mu.Unlock()
}
func (s *sentEvents) Flush(time.Duration) bool              { return true }
func (s *sentEvents) FlushWithContext(context.Context) bool { return true }
func (s *sentEvents) Close()                                {}

// Every support reference on screen must be on a reported event, including timeouts and resets that the reporter would
// drop as expected faults; a server refusal keeps the server's own reference.
func TestEveryShownReferenceHasAnEvent(t *testing.T) {
	sent := &sentEvents{}
	defer errorreport.Install(errorreport.NewReporterOn(sent))()
	c := testCore(t)
	allowReports(t)
	for _, area := range []string{"terminal", "files"} {
		shown := c.shown(area, connectFailure(relaysUnusable, "m_box", "Paperboat could not connect to box", "Retry.", syscall.ETIMEDOUT))
		if shown.reference == "" {
			t.Fatalf("%s: no reference shown", area)
		}
		sent.mu.Lock()
		found := slices.ContainsFunc(sent.events, func(e *sentry.Event) bool { return e.Tags["support_reference"] == shown.reference })
		sent.mu.Unlock()
		if !found {
			t.Fatalf("%s: reference %s shown but no event carries it", area, shown.reference)
		}
	}
	server := c.shown("machines", apiFailure("Paperboat could not list machines", &api.APIError{Status: 500, SupportReference: "support_server1"}))
	if server.reference != "support_server1" {
		t.Fatalf("server refusal shows %q, want the server's own reference", server.reference)
	}
}

func TestFailureStreakIsReportedOnce(t *testing.T) {
	c := testCore(t)
	allowReports(t)
	broken := failure("server", "Paperboat could not list the Inbox.", syscall.EIO)
	sent := 0
	for range 5 {
		if _, reported := c.report("inbox", broken); reported {
			sent++
		}
	}
	if sent != 1 {
		t.Fatalf("a streak of 5 identical failures was reported %d times", sent)
	}
	if _, sent := c.report("inbox", failure("network", "other", nil)); !sent {
		t.Fatal("a different failure in the same streak was not reported")
	}
	if _, sent := c.report("inbox", failure("signed_out", "signed out", nil)); sent {
		t.Fatal("a user outcome was reported")
	}
	if _, err := c.Call("inbox.list", "{}"); err != nil {
		t.Fatal(err)
	}
	if _, sent := c.report("inbox", broken); !sent {
		t.Fatal("the first failure after a success was not reported")
	}
}

func TestSignedInDeviceRefusesASecondSignIn(t *testing.T) {
	c := testCore(t)
	profile := config.Profile{Version: config.ProfileVersion, Issuer: c.issuer, CLIClientSessionID: "cli_1", MachineID: "machine_1"}
	if err := c.store.Save(profile, config.Credential{AccessToken: "a", RefreshToken: "r", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	_, err := c.signInStart(nil)
	var u *userError
	if !errors.As(err, &u) || u.code != "invalid_request" {
		t.Fatalf("signInStart on a signed-in device = %v, want invalid_request", err)
	}
}

func TestNoSessionLoadsWhileSigningOut(t *testing.T) {
	c := testCore(t)
	c.mu.Lock()
	c.signingOut = true
	c.mu.Unlock()
	_, err := c.currentSession()
	var u *userError
	if !errors.As(err, &u) || u.code != "signed_out" {
		t.Fatalf("currentSession while signing out = %v, want signed_out", err)
	}
}

func TestTypedAheadInputOnlyReplaysIntoAQuickResume(t *testing.T) {
	c, events := sendCore(t)
	term := &terminal{core: c, handle: "t_1"}
	c.mu.Lock()
	c.terminals[term.handle] = term
	c.mu.Unlock()
	if err := c.TerminalWrite("t_1", []byte("ls\r")); err != nil {
		t.Fatal(err)
	}
	if err := c.TerminalWrite("t_1", make([]byte, maxPendingInput)); err == nil {
		t.Fatal("input over the reconnect buffer was accepted silently")
	}
	for _, tc := range []struct {
		name    string
		resumed bool
		age     time.Duration
		want    string
	}{
		{"first attach", false, 0, "ls\r"},
		{"quick resume", true, 0, "ls\r"},
		{"fresh attach after a drop", false, 0, ""},
		{"late resume", true, 2 * pendingInputAge, ""},
	} {
		// Keys a silent link already took are in the queue, and the next link sends them: they are not "not sent".
		term.queue = resolver.NewTerminalInputQueue(4)
		if _, err := term.queue.Enqueue([]byte("sent by the next link")); err != nil {
			t.Fatal(err)
		}
		term.mu.Lock()
		term.conn, term.linked, term.pending, term.pendingAt = nil, false, []byte("ls\r"), time.Now().Add(-tc.age)
		term.mu.Unlock()
		conn := &recordingConn{}
		term.link(conn, tc.resumed, term.currentEpoch())
		term.flush()
		if got := string(conn.written); got != tc.want {
			t.Errorf("%s: replayed %q, want %q", tc.name, got, tc.want)
		}
		message := waitEvent(t, events, func(e map[string]any) bool { return e["state"] == "attached" })["message"]
		if tc.want == "" && message != "The last keys you typed were not sent. Check the screen before typing again." || tc.want != "" && message != nil {
			t.Errorf("%s: the person was told %q", tc.name, message)
		}
		if len(term.queue.After(0)) != 1 {
			t.Errorf("%s: the queued keys did not stay for the next link", tc.name)
		}
		term.unsentAt = time.Time{}
	}
}

type recordingConn struct{ written []byte }

func (r *recordingConn) Read([]byte) (int, error) { return 0, io.EOF }
func (r *recordingConn) Write(p []byte) (int, error) {
	r.written = append(r.written, p...)
	return len(p), nil
}
func (r *recordingConn) Close() error                { return nil }
func (r *recordingConn) Resize(uint16, uint16) error { return nil }
func (r *recordingConn) Wait() (int, error)          { return 0, nil }

func TestServerChoiceIsHTTPSOnlyAndSaved(t *testing.T) {
	c := testCore(t)
	checked := ""
	original := checkServer
	t.Cleanup(func() { checkServer = original })
	checkServer = func(_ context.Context, _ *Core, issuer string) error { checked = issuer; return nil }
	for _, bad := range []string{"http://pb.example.test", "https://user@pb.example.test", "https://pb.example.test/api", "https://pb.example.test/?x=1", "ftp://pb.example.test", "https://pb.example.test.", "https://pаypal.example.test"} {
		if _, err := c.Call("server.set", `{"url":"`+bad+`"}`); err == nil {
			t.Errorf("server.set accepted %q", bad)
		}
	}
	if _, err := c.Call("server.set", `{"url":"PB.Example.test:8443/"}`); err != nil {
		t.Fatal(err)
	}
	if checked != "https://pb.example.test:8443" {
		t.Fatalf("checked %q", checked)
	}
	reopened, err := New(c.dataDir, "https://api.example.test", "Test device", &fakePlatform{})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if reopened.issuer != "https://pb.example.test:8443" || !reopened.customServer {
		t.Fatalf("reopened on %q (custom %v)", reopened.issuer, reopened.customServer)
	}
	if _, err := reopened.Call("server.set", `{"url":""}`); err != nil {
		t.Fatal(err)
	}
	again, err := New(c.dataDir, "https://api.example.test", "Test device", &fakePlatform{})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if again.issuer != "https://api.example.test" || again.customServer {
		t.Fatalf("after choosing the build's server again the device is on %q", again.issuer)
	}
}

// A server with its own CA only said "check the address and the connection".
func TestServerWithAnUnknownCertificateSaysToInstallItsCA(t *testing.T) {
	server := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	_, err := testCore(t).Call("server.set", `{"url":"`+server.URL+`"}`)
	if err == nil || !strings.Contains(err.Error(), "Install the server's CA certificate") {
		t.Fatalf("server.set = %v", err)
	}
}

func TestServerChoiceNeedsASignedOutDevice(t *testing.T) {
	c := testCore(t)
	profile := config.Profile{Version: config.ProfileVersion, Issuer: c.issuer, CLIClientSessionID: "cli_1", MachineID: "machine_1"}
	if err := c.store.Save(profile, config.Credential{AccessToken: "a", RefreshToken: "r", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Call("server.set", `{"url":"https://pb.example.test"}`); err == nil {
		t.Fatal("a signed-in device changed its server")
	}
}

func TestChosenServerOnlyPinsItsOwnDomain(t *testing.T) {
	c := testCore(t)
	c.issuer, c.customServer = "https://api.selfhost.test", true
	if got := c.pinDomain(c.session, "bank.example"); got != "" {
		t.Fatalf("a chosen server pinned %q outside its own domain", got)
	}
	if got := c.pinDomain(c.session, "boats.selfhost.test"); got != "boats.selfhost.test" {
		t.Fatalf("pinDomain under the server's own domain = %q", got)
	}
}

// The server's machine states are pending|online|offline|disconnected|revoked|deleted; "active" is not one of them.
func TestMachineRowOffersTerminalAndFilesLikeTheConsole(t *testing.T) {
	// One machine exactly as the test server listed it to its account.
	const listed = `{"permissions":["terminal","exec","managed_ssh","files","tunnel_manage","private_access"],
		"id":"machine_83d685c7","alias":"mobiletest-m1","state":"online","online":true,"platform":"linux",
		"capabilities":{"file_receive":{"configured":true,"observed":true},"terminal_host":{"configured":true,"observed":true},"tunnel_host":{"configured":true,"observed":true}},
		"assigned_ip":"127.100.1.1"}`
	for _, tc := range []struct {
		name           string
		edit           func(*api.UserMachine)
		terminal, file bool
	}{
		{"online", func(*api.UserMachine) {}, true, true},
		{"offline", func(m *api.UserMachine) { m.State, m.Online = "offline", false }, false, false},
		{"no terminal host", func(m *api.UserMachine) { m.Capabilities.TerminalHost.Observed = false }, false, true},
		{"policy off", func(m *api.UserMachine) { m.Permissions = []string{"files"} }, false, true},
		{"starting", func(m *api.UserMachine) { m.Capabilities.FileReceive.Observed = false }, true, false},
		{"files off for everybody", func(m *api.UserMachine) { m.Capabilities.FileReceive.Configured = false }, true, false},
	} {
		var m api.UserMachine
		if err := json.Unmarshal([]byte(listed), &m); err != nil {
			t.Fatal(err)
		}
		tc.edit(&m)
		row := machineRow(m, "local.example.test", "acct_me")
		if (row["terminalBlocked"] == "") != tc.terminal || (row["filesBlocked"] == "") != tc.file {
			t.Errorf("%s: blocked reasons %q %q disagree with canTerminal/canReceiveFiles", tc.name, row["terminalBlocked"], row["filesBlocked"])
		}
		if want := tc.name == "offline" || tc.name == "starting"; row["canReceiveLater"] != want {
			t.Errorf("%s: canReceiveLater=%v, want %v", tc.name, row["canReceiveLater"], want)
		}
		if row["canShare"] != tc.file {
			t.Errorf("%s: canShare=%v, want %v", tc.name, row["canShare"], tc.file)
		}
		m.OwnerAccount = "acct_other"
		if machineRow(m, "", "acct_me")["canShare"] != false {
			t.Errorf("%s: another person's machine is offered to hold a share", tc.name)
		}
		if row["canTerminal"] != tc.terminal || row["canReceiveFiles"] != tc.file {
			t.Errorf("%s: canTerminal=%v canReceiveFiles=%v; want %v %v", tc.name, row["canTerminal"], row["canReceiveFiles"], tc.terminal, tc.file)
		}
	}
}

// "Shared with you" is the console's machineOwner: not team-owned and owned by another account. The server's
// shared only says "is in some team", so an own machine shared into a team (seen in Personal and in the team)
// is not shared with you, and the row carries owner_account for the app to decide the same way.
func TestSharedWithYouMeansAnotherAccountsMachine(t *testing.T) {
	base := api.UserMachine{ID: "mch_1", State: "online", Online: true}
	base.Capabilities.FileReceive = api.MachineCapability{Configured: true, Observed: true}
	base.Capabilities.TunnelHost = api.MachineCapability{Configured: true, Observed: true}
	for _, tc := range []struct {
		name     string
		machine  api.UserMachine
		shared   bool
		canShare bool
		canHold  bool
		carries  bool
	}{
		{"own machine", api.UserMachine{OwnerAccount: "acct_me"}, false, true, true, true},
		{"own machine in a team, in Personal", api.UserMachine{OwnerAccount: "acct_me", InTeam: true}, false, true, true, true},
		{"own machine in a team, in the team", api.UserMachine{OwnerAccount: "acct_me", InTeam: true}, false, true, true, true},
		{"someone else's machine", api.UserMachine{OwnerAccount: "acct_other", InTeam: true}, true, false, false, false},
		{"someone else's machine in no team", api.UserMachine{OwnerAccount: "acct_other"}, true, false, false, false},
		{"a team's machine", api.UserMachine{OwnerTeamID: "team_1", InTeam: true}, false, false, false, false},
		{"a team's machine I manage", api.UserMachine{OwnerTeamID: "team_1", InTeam: true, CanManage: true}, false, true, false, true},
	} {
		m := base
		m.OwnerAccount, m.OwnerTeamID, m.InTeam, m.CanManage = tc.machine.OwnerAccount, tc.machine.OwnerTeamID, tc.machine.InTeam, tc.machine.CanManage
		if got := sharedWithYou(m, "acct_me"); got != tc.shared {
			t.Errorf("%s: sharedWithYou = %v, want %v", tc.name, got, tc.shared)
		}
		row := machineRow(m, "", "acct_me")
		if row["ownerAccount"] != tc.machine.OwnerAccount {
			t.Errorf("%s: row ownerAccount = %v, want %v (the app decides from it)", tc.name, row["ownerAccount"], tc.machine.OwnerAccount)
		}
		if _, sent := row["shared"]; sent {
			t.Errorf("%s: row still sends the server's shared (is in some team)", tc.name)
		}
		if row["canShare"] != tc.canShare {
			t.Errorf("%s: canShare = %v, want %v", tc.name, row["canShare"], tc.canShare)
		}
		if got := canHold(m, "acct_me"); got != tc.canHold {
			t.Errorf("%s: canHold = %v, want %v", tc.name, got, tc.canHold)
		}
		own := base
		own.ID, own.OwnerAccount = "mch_own", "acct_me"
		teams, theirs := api.UserMachine{ID: "mch_t", OwnerTeamID: "team_1"}, api.UserMachine{ID: "mch_o", OwnerAccount: "acct_other"}
		for _, destination := range []api.UserMachine{teams, theirs} {
			if got := carrierFor([]api.UserMachine{m}, destination, "acct_me", "") == 0; got != tc.carries {
				t.Errorf("%s: carries to %s = %v, want %v", tc.name, destination.ID, got, tc.carries)
			}
		}
		// The server lets a team's machine keep nothing for one's own computer.
		if got := carrierFor([]api.UserMachine{m}, own, "acct_me", "") == 0; got != tc.canHold {
			t.Errorf("%s: carries to one's own computer = %v, want %v", tc.name, got, tc.canHold)
		}
		if tc.machine.OwnerTeamID != "" && carrierFor([]api.UserMachine{m, own}, teams, "acct_me", "") != 1 {
			t.Errorf("%s: chosen although one of the account's own is on", tc.name)
		}
		if carrierFor([]api.UserMachine{m, own}, teams, "acct_me", "mch_gone") != -1 {
			t.Errorf("%s: another machine took the place of the one that has the files", tc.name)
		}
	}
}

// The phone gateway is the laptop's proxy over the published services.
func TestGatewayRoutesAndPagesLikeTheLaptop(t *testing.T) {
	c := testCore(t)
	g, dialed := testGateway(t, c)
	for host, want := range map[string]string{
		"8000.homelab.example.test":   "mch_1:8000",
		"photos.homelab.example.test": "mch_1:8000", // a port's name
		"app.homelab.example.test":    "mch_1:9000", // any other name: the front desk
	} {
		if w := serveGateway(g, host, ""); w.Code != http.StatusOK || dialed() != want {
			t.Errorf("%s: status %d, dialed %q; want %q", host, w.Code, dialed(), want)
		}
	}
	for host, wantDial := range map[string]string{"100.127.0.1": "", "example.test": "", "homelab.example.test": "mch_1:8000"} { // a machine's page checks its machine once
		w := serveGateway(g, host, "")
		if w.Code != http.StatusOK || dialed() != wantDial || !strings.Contains(w.Body.String(), "8000") || !strings.Contains(w.Body.String(), "photos") {
			t.Errorf("%s: status %d, dialed %q; want the page listing homelab's ports and dial %q", host, w.Code, dialed(), wantDial)
		}
	}
	for _, host := range []string{"8001.homelab.example.test", "twin.example.test", "8000.twin.example.test", "nobody.example.test"} {
		if w := serveGateway(g, host, ""); w.Code < 400 || dialed() != "" {
			t.Errorf("%s: status %d, dialed %q; want refused without a dial, as the laptop", host, w.Code, dialed())
		}
	}
}

// The phone's index and machine page list each machine and port by name and by its 100.127.x.y address, however the
// page was opened (shared page code: splitdns TestPagesShowBothAddressesHoweverOpened).
func TestGatewayPagesShowBothAddresses(t *testing.T) {
	c := testCore(t)
	g, _ := testGateway(t, c)
	want := []string{
		`href="http://homelab.example.test/"`, `href="http://100.127.1.7/"`,
		`href="http://8000.homelab.example.test/"`, `href="http://100.127.1.7:8000/"`,
	}
	for _, host := range []string{"100.127.0.1", "example.test", "100.127.1.7", "homelab.example.test"} {
		r := httptest.NewRequest(http.MethodGet, "http://"+host+"/?tab=ports", nil)
		w := httptest.NewRecorder()
		g.serveHTTP(w, r)
		body := w.Body.String()
		for _, link := range want {
			if !strings.Contains(body, link) {
				t.Errorf("page opened as %s lacks %s", host, link)
			}
		}
	}
}

type noPathDial struct{}

func (noPathDial) Error() string           { return "no path" }
func (noPathDial) DiagnosticReach() string { return "no_path" }

// The phone's machine page checks its machine over the gateway's own dialer and still lists the ports when it fails.
func TestGatewayMachinePageSaysWhenTheMachineCannotBeReached(t *testing.T) {
	c := testCore(t)
	g, _ := testGateway(t, c)
	g.dialMachine = func(context.Context, string, int) (net.Conn, error) { return nil, noPathDial{} }
	body := serveGateway(g, "homelab.example.test", "").Body.String()
	for _, want := range []string{"Can't reach homelab right now", "There is no direct or relay path", `href="?tab=services&amp;retry=1"`, "8000"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q:\n%s", want, body)
		}
	}
}

// The phone's page for a port that an access rule closes has the laptop's words; one that nobody blocks keeps its answer.
func TestGatewaySaysThatARuleBlocksThePort(t *testing.T) {
	c := testCore(t)
	g, dialed := testGateway(t, c)
	const words = "An access rule blocks port 5432 on this machine; the machine's owner can change that."
	g.blockedPort = func(_ context.Context, machineID string, port int) *lanroute.Refusal {
		if machineID == "" || port != 5432 {
			return nil
		}
		return &lanroute.Refusal{Err: lanroute.ErrBlocked, Message: words}
	}
	if w := serveGateway(g, "5432.homelab.example.test", ""); w.Code != http.StatusForbidden || !strings.Contains(strings.ReplaceAll(w.Body.String(), "&#39;", "'"), words) {
		t.Errorf("blocked port: %d %s", w.Code, w.Body.String())
	}
	if w := serveGateway(g, "5433.homelab.example.test", ""); w.Code == http.StatusForbidden || strings.Contains(w.Body.String(), "access rule") {
		t.Errorf("a port nobody blocks: %d %s", w.Code, w.Body.String())
	}
	if d := dialed(); d != "" {
		t.Errorf("dialed %s", d)
	}
}

// testGateway is a gateway whose machines are one local web server: each dial records "<machine>:<port>".
func testGateway(t *testing.T, c *Core) (*gateway, func() string) {
	t.Helper()
	service := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "service") }))
	service.Config.SetKeepAlivesEnabled(false) // one dial per request; pool reuse is splitdns's own test
	service.Start()
	t.Cleanup(service.Close)
	var mu sync.Mutex
	last := ""
	g := &gateway{core: c, certs: map[string]*tls.Certificate{}, dialMachine: func(ctx context.Context, machineID string, port int) (net.Conn, error) {
		mu.Lock()
		last = machineID + ":" + strconv.Itoa(port)
		mu.Unlock()
		return (&net.Dialer{}).DialContext(ctx, "tcp", service.Listener.Addr().String())
	}}
	return g, func() string { mu.Lock(); defer mu.Unlock(); d := last; last = ""; return d }
}

func serveGateway(g *gateway, host, sni string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "http://"+host+"/", nil)
	if sni != "" {
		r.TLS = &tls.ConnectionState{ServerName: sni}
	}
	g.serveHTTP(w, r)
	return w
}

// The phone's page for a machine's name has the services this viewer may use and, on a second tab, its ports. A phone
// without Paperboat's certificate opens it over http, and its links then stay http.
func TestGatewayPageShowsPublishedServices(t *testing.T) {
	c := testCore(t)
	g, dialed := testGateway(t, c)
	online := func(id, alias, address string) api.UserMachine {
		return api.UserMachine{ID: id, Alias: alias, State: "online", Online: true, NetworkApproved: true, AssignedIP: address}
	}
	c.inventory.set(0, []api.UserMachine{online("mch_1", "homelab", "127.100.1.7"), online("mch_2", "idle", "127.100.1.8")},
		[]api.MachineServicesMachine{{MachineID: "mch_1", Alias: "homelab", ExpiresAt: time.Now().Add(time.Hour), ExitNode: true,
			Services: []api.MachineServicePort{{Port: 8000}}, PortNames: []api.PortName{{Name: "photos", Port: 8000}},
			TopLevelNames: []api.PortName{{Name: "coolify", Port: 8000}}, BlockedServices: []api.BlockedService{{Name: "secretbox"}},
			LANServices: []api.LANService{
				{ID: "svc_nas", Name: "nas", Names: []string{"nas.homelab"}, Kind: "host", Target: "192.168.1.20", Ports: "22,8000-8001", Address: "127.100.128.5"},
				{ID: "svc_web", Name: "web", Names: []string{"web", "web.homelab"}, Kind: "host", Target: "192.168.1.21", Ports: "80", Address: "127.100.128.6"},
				{ID: "svc_net", Name: "office", Kind: "subnet", Target: "192.168.1.0/24"},
				{ID: "svc_app", Name: "wiki", Names: []string{"wiki.nas.homelab"}, Kind: "host_port", Target: "192.168.1.20", Port: 8000},
			}}}, "example.test")
	has := func(page, body string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s lacks %q:\n%s", page, w, body)
			}
		}
	}
	secure := serveGateway(g, "homelab.example.test", "homelab.example.test").Body.String()
	has("the machine page", secure, `aria-current="page">Published services`, `href="https://photos.homelab.example.test/"`, "App, port 8000",
		`href="https://coolify.example.test/"`, `href="https://web.example.test/"`, `href="https://wiki.nas.homelab.example.test/"`,
		`href="https://nas.homelab.example.test/"`, "Device, 192.168.1.20", "Network", "192.168.1.0/24", "App on 192.168.1.20", "Exit node")
	for _, never := range []string{"secretbox", "pb exit use", "coolify.homelab", "web.homelab"} {
		if strings.Contains(secure, never) {
			t.Errorf("the phone's page has %q", never)
		}
	}
	plain := serveGateway(g, "homelab.example.test", "").Body.String()
	has("the page over http", plain, `href="http://photos.homelab.example.test/"`, `href="http://nas.homelab.example.test/"`)
	dialed()
	has("the device's address over http", serveGateway(g, "100.127.128.5", "").Body.String(), "<h1>nas.homelab</h1>")
	device := serveGateway(g, "nas.homelab.example.test", "nas.homelab.example.test")
	has("the device page", device.Body.String(), "<h1>nas.homelab</h1>", "wiki", "App on 192.168.1.20")
	if device.Code != http.StatusOK || strings.Contains(device.Body.String(), "photos") {
		t.Errorf("device page: status %d, or it lists another target's Apps:\n%s", device.Code, device.Body.String())
	}
	r := httptest.NewRequest(http.MethodGet, "https://nas.homelab.example.test/?tab=ports", nil)
	r.TLS = &tls.ConnectionState{ServerName: "nas.homelab.example.test"}
	ports := httptest.NewRecorder()
	g.serveHTTP(ports, r)
	has("the device's ports", ports.Body.String(), `href="https://22.nas.homelab.example.test/"`, `href="https://8000.nas.homelab.example.test/"`, `href="https://8001.nas.homelab.example.test/"`)
	if dialed() != "" {
		t.Error("a device page dialed the machine")
	}
	// A machine with nothing published still has a page: the app's "Open in browser" opens it.
	idle := serveGateway(g, "idle.example.test", "idle.example.test")
	has("an idle machine's page", idle.Body.String(), "No open ports on idle yet")
	p, err := g.currentProxy()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.GetCertificate(&tls.ClientHelloInfo{ServerName: "idle.example.test"}); err != nil {
		t.Errorf("an idle machine's page has no certificate: %v", err)
	}
}

// Routes follow the laptop's rules, and a connection never carries a request to a machine that no longer holds the
// address.
func TestGatewayRoutesFollowTheLaptopRules(t *testing.T) {
	c := testCore(t)
	g, dialed := testGateway(t, c)
	if w := serveGateway(g, "8000.homelab.example.test", "8000.homelab.example.test"); w.Code != http.StatusOK || dialed() != "mch_1:8000" {
		t.Fatalf("matching SNI: %d", w.Code)
	}
	if w := serveGateway(g, "8000.homelab.example.test", "photos.homelab.example.test"); w.Code != http.StatusMisdirectedRequest {
		t.Fatalf("Host and SNI differ: %d; want 421 as the laptop", w.Code)
	}
	if route := c.inventory.browserRoutes()["photos.homelab.example.test"]; route.Port != 8000 {
		t.Fatalf("a name listed twice keeps its first port, as the laptop: %+v", route)
	}
	// The device's CA signs only for names the gateway routes: not another domain, not a machine nobody published.
	p, err := g.currentProxy()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"www.bank.test", "8000.nobody.example.test"} {
		if _, err := p.GetCertificate(&tls.ClientHelloInfo{ServerName: name}); err == nil {
			t.Errorf("%s: the gateway issued a certificate", name)
		}
	}
	if _, err := p.GetCertificate(&tls.ClientHelloInfo{ServerName: "8000.homelab.example.test"}); err != nil {
		t.Errorf("a routed name got no certificate: %v", err)
	}
	// homelab's address now belongs to another machine: the kept connection to mch_1 must not carry the request.
	moved := []api.UserMachine{{ID: "mch_9", Alias: "Homelab", State: "online", Online: true, NetworkApproved: true, AssignedIP: "127.100.1.7"}}
	services := []api.MachineServicesMachine{{MachineID: "mch_9", Services: []api.MachineServicePort{{Port: 8000}}, ExpiresAt: time.Now().Add(time.Hour)}}
	c.inventory.set(0, moved, services, "example.test")
	if w := serveGateway(g, "8000.homelab.example.test", ""); w.Code != http.StatusOK || dialed() != "mch_9:8000" {
		t.Fatalf("after the address moved: status %d, dialed %q; want a new dial to mch_9", w.Code, dialed())
	}
	c.inventory.set(0, []api.UserMachine{{ID: "mch_9", Alias: "Homelab", State: "offline", AssignedIP: "127.100.1.7", NetworkApproved: true}}, services, "example.test")
	if w := serveGateway(g, "8000.homelab.example.test", ""); w.Code < 400 || dialed() != "" {
		t.Fatalf("offline machine: status %d, dialed %q; want refused", w.Code, dialed())
	}
	for name, edit := range map[string]func(*api.UserMachine, *api.MachineServicesMachine){
		"unapproved":      func(m *api.UserMachine, _ *api.MachineServicesMachine) { m.NetworkApproved = false },
		"expired listing": func(_ *api.UserMachine, s *api.MachineServicesMachine) { s.ExpiresAt = time.Now().Add(-time.Minute) },
	} {
		m := api.UserMachine{ID: "mch_1", Alias: "Homelab", State: "online", Online: true, NetworkApproved: true, AssignedIP: "127.100.1.7"}
		s := api.MachineServicesMachine{MachineID: "mch_1", Services: []api.MachineServicePort{{Port: 8000}}, ExpiresAt: time.Now().Add(time.Hour)}
		edit(&m, &s)
		if routes := browserRoutes(map[string]api.UserMachine{"homelab": m}, []api.MachineServicesMachine{s}, nil, nil, "example.test"); len(routes) != 0 {
			t.Errorf("%s: routed %v", name, routes)
		}
	}
}

// Android's Private DNS in hostname mode bypasses the VPN's DNS, so machine names fail, and it takes the app's own
// lookups too: the app is slow or fails with the VPN off as well. The VPN state names it on or off, and every change is
// announced.
func TestVPNStateNamesPrivateDNS(t *testing.T) {
	platform := &eventPlatform{events: make(chan map[string]any, 16)}
	c, err := New(t.TempDir(), "https://api.example.test", "Test device", platform)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	next := func() map[string]any {
		t.Helper()
		select {
		case event := <-platform.events:
			return event
		case <-time.After(time.Second):
			t.Fatal("a change of Private DNS was not announced")
			return nil
		}
	}
	c.NetworkChanged("192.0.2.1", "dns.adguard-dns.com", "wlan0", 100)
	if got := c.vpnState(); got["state"] != "off" || got["privateDns"] != "dns.adguard-dns.com" {
		t.Fatalf("with the VPN off: %v", got)
	}
	if event := next(); event["type"] != "vpn" || event["privateDns"] != "dns.adguard-dns.com" {
		t.Fatalf("event %v; want the vpn state naming Private DNS", event)
	}
	c.mu.Lock()
	c.vpn = &vpnStack{}
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.vpn = nil; c.mu.Unlock() }()
	if got := c.vpnState(); got["state"] != "on" || got["privateDns"] != "dns.adguard-dns.com" {
		t.Fatalf("with the VPN on: %v", got)
	}
	c.NetworkChanged("192.0.2.1", "", "wlan0", 100)
	if event := next(); event["type"] != "vpn" || event["privateDns"] != nil {
		t.Fatalf("event %v; want a vpn state without privateDns", event)
	}
}

// Receiving runs in the background, so a failed collection shows in the inbox: the path that failed and its support
// reference, gone once a collection connects again or the account signs out.
func TestReceiveFailureShowsInTheInboxWithItsStep(t *testing.T) {
	c := testCore(t)
	allowReports(t)
	c.receiveFailed(t.Context(), connectFailure(relaysUnusable, "m_box", "Paperboat could not connect to box", "This phone tries again on its own.", syscall.ETIMEDOUT))
	listed, err := c.inboxList(nil)
	if err != nil {
		t.Fatal(err)
	}
	text, _ := listed.(map[string]any)["error"].(string)
	if !strings.HasPrefix(text, "Paperboat could not connect to box. This phone tries again on its own.") || !strings.Contains(text, "Support reference: support_") {
		t.Fatalf("inbox error = %q", text)
	}
	c.receiveFailed(t.Context(), nil)
	if listed, _ := c.inboxList(nil); listed.(map[string]any)["error"] != nil {
		t.Fatalf("a started collection left the error: %v", listed)
	}
	c.receiveFailed(t.Context(), connectFailure(relaysUnusable, "m_box", "Paperboat could not connect to box", "This phone tries again on its own.", syscall.ETIMEDOUT))
	if _, err := c.signOut(nil); err != nil {
		t.Fatal(err)
	}
	if listed, _ := c.inboxList(nil); listed.(map[string]any)["error"] != nil {
		t.Fatalf("sign-out kept the last account's receive failure: %v", listed)
	}
}

// relaysUnusable is a runtime that tried direct and knows no relay is usable from here.
var relaysUnusable = tunnel.NativeTransport{Relay: tailnet.RegionalStatus{Reason: "no_authorized_common_node"}}

type stagedFailure string

func (s stagedFailure) Error() string           { return "peer operation failed at " + string(s) }
func (s stagedFailure) DiagnosticStage() string { return string(s) }

// outerUnknown is the terminal tunnel's wrapper: it names no stage of its own.
type outerUnknown struct{ inner error }

func (o outerUnknown) Error() string           { return "native terminal transport unavailable" }
func (o outerUnknown) Unwrap() error           { return o.inner }
func (o outerUnknown) DiagnosticStage() string { return "unknown" }

// A shown connection error names only what is known for that machine: the path still in use that dropped, or the
// machine's own report of no relay. This device's relay status describes the machine last dialed, so it is never named;
// an authorization refusal or a non-network error gets the plain sentence.
func TestConnectFailureNamesOnlyAKnownPath(t *testing.T) {
	const plain = "Paperboat could not connect to box. Retry."
	wss := tunnel.NativeTransport{Relay: tailnet.RegionalStatus{NodeID: "n1", LocalTransport: "derp_wss"}}
	active := tunnel.NativeTransport{Paths: map[string]string{"m_box": "direct"}}
	relay := tailnet.RegionalStatus{NodeID: "n1", LocalTransport: "derp_udp"}
	offRelay := tunnel.NativeTransport{Relay: relay, NoRelay: map[string]bool{"m_box": true}}
	otherOffRelay := tunnel.NativeTransport{Relay: relay, NoRelay: map[string]bool{"m_other": true}}
	for _, tc := range []struct {
		name   string
		native tunnel.NativeTransport
		err    error
		want   string
	}{
		{"relays unusable here says nothing of the machine", relaysUnusable, stagedFailure("peer_connect"), plain},
		{"relay up on this phone says nothing of the machine", wss, stagedFailure("peer_connect"), plain},
		{"active path dropped", active, context.DeadlineExceeded, "Paperboat could not connect to box: the direct connection dropped. Retry."},
		// The phone reaches the relay but the machine never does (private addresses only).
		{"machine not on the relay", offRelay, stagedFailure("peer_connect"), "Paperboat could not connect to box: the machine has not connected to Paperboat's relay, so it may be offline or its network blocks it. Retry."},
		{"terminal wrapper hides the stage", offRelay, outerUnknown{stagedFailure("peer_connect")}, "Paperboat could not connect to box: the machine has not connected to Paperboat's relay, so it may be offline or its network blocks it. Retry."},
		{"another machine is off the relay", otherOffRelay, stagedFailure("peer_connect"), plain},
		{"wrapper over an authorization refusal", offRelay, outerUnknown{stagedFailure("peer_authority")}, plain},
		{"authorization refusal", relaysUnusable, stagedFailure("peer_authority"), plain},
		{"not a network error", relaysUnusable, errors.New("bad grant"), plain},
		{"relay state unknown", tunnel.NativeTransport{}, syscall.ETIMEDOUT, plain},
		{"no runtime", (*tunnel.PeerTerminalTunnel)(nil).NativeTransport(), syscall.ETIMEDOUT, plain},
	} {
		var shown *userError
		if !errors.As(connectFailure(tc.native, "m_box", "Paperboat could not connect to box", "Retry.", tc.err), &shown) {
			t.Fatalf("%s: not a shown failure", tc.name)
		}
		if shown.message != tc.want || shown.code != "network" {
			t.Fatalf("%s: %s %q, want %q", tc.name, shown.code, shown.message, tc.want)
		}
	}
}

// A collection stopped while its failure is being recorded (sign-out clears the inbox error, maybe after the
// receiver's stop budget ran out) records nothing: the next account must not see it.
func TestReceiveFailureOfAStoppedCollectionIsDropped(t *testing.T) {
	c := testCore(t)
	parent, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	c.mu.Lock()
	go func() {
		defer close(done)
		c.receiveFailed(parent, connectFailure(relaysUnusable, "m_box", "Paperboat could not connect to box", "This phone tries again on its own.", syscall.ETIMEDOUT))
	}()
	time.Sleep(50 * time.Millisecond) // past its first stopped check, waiting for the lock
	stop()
	c.mu.Unlock()
	<-done
	if listed, _ := c.inboxList(nil); listed.(map[string]any)["error"] != nil {
		t.Fatalf("a stopped collection recorded its failure: %v", listed)
	}
}

// With its machine offline a published name, short or under the machine's, resolves and says so, over http and https.
func TestAnOfflineMachinesNamesSayOffline(t *testing.T) {
	c := testCore(t)
	g, dialed := testGateway(t, c)
	lab := api.UserMachine{ID: "mch_1", Alias: "homelab", State: "online", Online: true, NetworkApproved: true, AssignedIP: "127.100.1.7"}
	c.inventory.set(0, []api.UserMachine{lab}, []api.MachineServicesMachine{{MachineID: "mch_1", Alias: "homelab", ExpiresAt: time.Now().Add(time.Hour),
		Services: []api.MachineServicePort{{Port: 8000}}, TopLevelNames: []api.PortName{{Name: "coolify", Port: 8000}},
		LANServices: []api.LANService{{ID: "svc_web", Name: "web", Names: []string{"web", "web.homelab"}, Kind: "host", Target: "192.168.1.21", Ports: "80", Address: "127.100.128.6"}}}}, "example.test")
	lab.State, lab.Online = "offline", false
	c.inventory.set(0, []api.UserMachine{lab}, nil, "example.test") // the server lists online machines only

	dns := &resolverDNS{core: c}
	for _, name := range []string{"coolify", "web"} {
		if addr, ok := dns.named(name); !ok || addr != vpnGateway {
			t.Errorf("%s resolves to %v %t, want the gateway", name, addr, ok)
		}
	}
	for _, host := range []string{"coolify.example.test", "web.example.test", "web.homelab.example.test"} {
		for _, sni := range []string{"", host} {
			page := serveGateway(g, host, sni)
			if page.Code != http.StatusServiceUnavailable || !strings.Contains(page.Body.String(), "homelab is offline") {
				t.Errorf("%s (sni %q): %d\n%s", host, sni, page.Code, page.Body.String())
			}
		}
		p, err := g.currentProxy()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.GetCertificate(&tls.ClientHelloInfo{ServerName: host}); err != nil {
			t.Errorf("%s: no certificate: %v", host, err)
		}
	}
	if dialed() != "" {
		t.Error("an offline name dialed the machine")
	}
	if _, ok := dns.named("nothing"); ok {
		t.Error("a name nobody published resolves")
	}
}

// An offline answer reads the lists again, so a machine that is back stops saying offline; another workspace starts
// without the names.
func TestAnOfflineNameIsReadAgain(t *testing.T) {
	c, _, _ := workspaceCore(t)
	call(t, c, "machines.list", "{}")
	g, _ := testGateway(t, c)
	d := &resolverDNS{core: c}
	g.reread = d.rereadOffline
	_, scope := c.session.selected()
	mac := api.UserMachine{ID: "mch_p", Alias: "mac", State: "online", Online: true, NetworkApproved: true, AssignedIP: "127.100.1.7"}
	gone := mac
	gone.State, gone.Online = "offline", false
	away := func() {
		t.Helper()
		c.inventory.set(scope, []api.UserMachine{mac}, []api.MachineServicesMachine{{MachineID: "mch_p", Alias: "mac", ExpiresAt: time.Now().Add(time.Hour),
			TopLevelNames: []api.PortName{{Name: "coolify", Port: 8000}}}}, "example.test")
		c.inventory.set(scope, []api.UserMachine{gone}, nil, "example.test")
		if c.inventory.offlineName("coolify.example.test") == nil {
			t.Fatal("coolify does not say offline")
		}
		d.lastRefresh = time.Time{}
	}
	away()
	if got := c.inventory.keptShortNames([]api.UserMachine{gone}); !slices.Equal(got, []string{"coolify"}) {
		t.Errorf("kept short names = %v", got)
	}
	d.lookup(t.Context(), "coolify")
	if c.inventory.offlineName("coolify.example.test") != nil {
		t.Error("the resolver did not read the lists again")
	}
	away()
	if page := serveGateway(g, "coolify.example.test", ""); page.Code == http.StatusServiceUnavailable {
		t.Errorf("the gateway still says offline:\n%s", page.Body.String())
	}
	away()
	call(t, c, "workspace.set", `{"id":"ws3"}`)
	if c.inventory.offlineName("coolify.example.test") != nil {
		t.Error("the other workspace keeps the name")
	}
}
