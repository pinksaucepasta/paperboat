//go:build windows

package localdns

import (
	"context"
	"errors"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var localServer = machineloopback.LocalDNS.Addr()

type fakeRegistry struct {
	keys      map[string]nrptRule
	policyKey bool
	failWrite string
}

func (f *fakeRegistry) exists(path string) (bool, error) {
	if path == nrptPolicyBase && f.policyKey {
		return true, nil
	}
	_, ok := f.keys[path]
	return ok, nil
}

func (f *fakeRegistry) write(path string, rule nrptRule) error {
	if path == f.failWrite {
		return errors.New("access denied")
	}
	f.keys[path] = rule
	return nil
}

func (f *fakeRegistry) remove(path string) (bool, error) {
	_, ok := f.keys[path]
	delete(f.keys, path)
	return ok, nil
}

type recorder struct{ refreshes, flushes int }

func newConfig(reg *fakeRegistry, calls *recorder) *nrptResolverConfig {
	return &nrptResolverConfig{
		registry:      reg,
		refreshPolicy: func(context.Context) error { calls.refreshes++; return nil },
		flushCache:    func(context.Context) error { calls.flushes++; return nil },
	}
}

func TestNRPTApplyWritesOneLocalRuleForTheDomain(t *testing.T) {
	reg, calls := &fakeRegistry{keys: map[string]nrptRule{}}, &recorder{}
	if err := newConfig(reg, calls).Apply(t.Context(), "Example.test", localServer); err != nil {
		t.Fatal(err)
	}
	want := map[string]nrptRule{nrptLocalRule: {suffix: ".example.test", server: "127.100.0.53"}}
	if !maps.Equal(reg.keys, want) {
		t.Fatalf("keys = %v, want %v", reg.keys, want)
	}
	if calls.refreshes != 0 || calls.flushes != 1 {
		t.Fatalf("refreshes=%d flushes=%d, want no policy refresh and one cache flush", calls.refreshes, calls.flushes)
	}
}

// Under group policy the local table is ignored, so the rule goes under the policy key too and policy is refreshed.
func TestNRPTApplyAlsoWritesUnderGroupPolicy(t *testing.T) {
	reg, calls := &fakeRegistry{keys: map[string]nrptRule{}, policyKey: true}, &recorder{}
	if err := newConfig(reg, calls).Apply(t.Context(), "example.test", localServer); err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(reg.keys)); !slices.Equal(got, []string{nrptPolicyRule, nrptLocalRule}) {
		t.Fatalf("keys = %v, want the local and the policy rule", got)
	}
	if calls.refreshes != 1 || calls.flushes != 1 {
		t.Fatalf("refreshes=%d flushes=%d, want one of each", calls.refreshes, calls.flushes)
	}
}

func TestNRPTApplyLeavesNoRuleWhenAWriteFails(t *testing.T) {
	reg := &fakeRegistry{keys: map[string]nrptRule{}, policyKey: true, failWrite: nrptPolicyRule}
	err := newConfig(reg, &recorder{}).Apply(t.Context(), "example.test", localServer)
	if err == nil || !strings.Contains(err.Error(), nrptPolicyRule) {
		t.Fatalf("Apply = %v, want an error naming the policy key", err)
	}
	if len(reg.keys) != 0 {
		t.Fatalf("a failed Apply left %v", reg.keys)
	}
}

// Remove deletes only Paperboat's rule (rules of other programs stay), and again after a crash finds nothing to do.
func TestNRPTRemoveDeletesExactlyOurRule(t *testing.T) {
	foreignLocal, foreignPolicy := nrptLocalBase+`\{11111111-2222-3333-4444-555555555555}`, nrptPolicyBase+`\{66666666-7777-8888-9999-000000000000}`
	reg, calls := &fakeRegistry{keys: map[string]nrptRule{
		nrptLocalRule:  {".example.test", "127.100.0.53"},
		nrptPolicyRule: {".example.test", "127.100.0.53"},
		foreignLocal:   {".corp.test", "10.0.0.1"},
		foreignPolicy:  {".corp.test", "10.0.0.1"},
	}}, &recorder{}
	config := newConfig(reg, calls)
	if err := config.Remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(reg.keys)); !slices.Equal(got, []string{foreignPolicy, foreignLocal}) {
		t.Fatalf("after Remove: %v, want only the foreign rules", got)
	}
	if calls.refreshes != 1 {
		t.Fatalf("refreshes = %d, want one after deleting the policy copy", calls.refreshes)
	}
	if err := config.Remove(t.Context()); err != nil || calls.refreshes != 1 || calls.flushes != 1 {
		t.Fatalf("second Remove = %v with %d refreshes, %d flushes; want nil and nothing done", err, calls.refreshes, calls.flushes)
	}
}

func TestNRPTApplyRefusesABadDomainOrServer(t *testing.T) {
	for _, tc := range []struct {
		domain string
		server netip.Addr
	}{
		{"", localServer},
		{"test", localServer},             // a single label would capture a whole TLD
		{"co.uk", localServer},            // a public suffix
		{"example.test.", localServer},    // trailing dot
		{"*.example.test", localServer},   // wildcard
		{"a;b.example.test", localServer}, // would split GenericDNSServers-style lists
		{"example.test", netip.Addr{}},    // missing server
		{"example.test", netip.MustParseAddr("8.8.8.8")},
		{"example.test", netip.MustParseAddr("127.0.0.1")}, // loopback, but not the guard-only address
		{"example.test", netip.MustParseAddr("::1")},
	} {
		reg := &fakeRegistry{keys: map[string]nrptRule{}}
		if err := newConfig(reg, &recorder{}).Apply(t.Context(), tc.domain, tc.server); err == nil || len(reg.keys) != 0 {
			t.Errorf("Apply(%q, %v) = %v with keys %v, want a refusal and nothing written", tc.domain, tc.server, err, reg.keys)
		}
	}
}

// The real registry writer under a scratch key: the four NRPT values as the DNS Client service reads them.
func TestNRPTMachineRegistryRoundTrip(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("requires an elevated token to write HKLM")
	}
	path := `SOFTWARE\PaperboatTest\` + nrptRuleID
	t.Cleanup(func() {
		_ = registry.DeleteKey(registry.LOCAL_MACHINE, path)
		_ = registry.DeleteKey(registry.LOCAL_MACHINE, `SOFTWARE\PaperboatTest`)
	})
	reg := machineRegistry{}
	if err := reg.write(path, nrptRule{".example.test", "127.100.0.53"}); err != nil {
		t.Fatal(err)
	}
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, path, registry.QUERY_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	version, _, versionErr := key.GetIntegerValue("Version")
	names, _, namesErr := key.GetStringsValue("Name")
	servers, _, serversErr := key.GetStringValue("GenericDNSServers")
	options, _, optionsErr := key.GetIntegerValue("ConfigOptions")
	key.Close()
	if err := errors.Join(versionErr, namesErr, serversErr, optionsErr); err != nil {
		t.Fatal(err)
	}
	if version != 1 || !slices.Equal(names, []string{".example.test"}) || servers != "127.100.0.53" || options != 8 {
		t.Fatalf("rule = version %d names %q servers %q options %d", version, names, servers, options)
	}
	if existed, err := reg.remove(path); !existed || err != nil {
		t.Fatalf("remove = %v, %v", existed, err)
	}
	if existed, err := reg.remove(path); existed || err != nil {
		t.Fatalf("second remove = %v, %v, want a missing key to be no error", existed, err)
	}
	if ok, err := reg.exists(path); ok || err != nil {
		t.Fatalf("exists after remove = %v, %v", ok, err)
	}
}

// End to end through the Windows resolver: with the rule applied, a name under the domain is answered by the server
// on 127.100.0.53; after Remove the rule is gone.
func TestNRPTRuleSendsTheDomainToTheLocalServer(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("requires an elevated token to write HKLM")
	}
	if ok, _ := (machineRegistry{}).exists(nrptLocalRule); ok {
		t.Skip("a Paperboat NRPT rule is installed on this machine; not replacing it")
	}
	const domain = "nrpt-check.example.test"
	answer := netip.MustParseAddr("127.100.128.9")
	conn, err := net.ListenPacket("udp4", net.JoinHostPort(localServer.String(), "53"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	go serveA(conn, answer)
	config := NewResolverConfig(t.TempDir())
	t.Cleanup(func() {
		if err := config.Remove(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if err := config.Apply(t.Context(), domain, localServer); err != nil {
		t.Fatal(err)
	}
	host := "svc.machine." + domain
	var addrs []string
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		addrs, err = net.DefaultResolver.LookupHost(ctx, host)
		cancel()
		if slices.Contains(addrs, answer.String()) {
			break
		}
	}
	if !slices.Contains(addrs, answer.String()) {
		t.Fatalf("lookup %s = %v, %v; want %s from the local server", host, addrs, err, answer)
	}
	if err := config.Remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ok, err := (machineRegistry{}).exists(nrptLocalRule); ok || err != nil {
		t.Fatalf("rule still present after Remove: %v, %v", ok, err)
	}
	// A name not asked before (nothing cached) no longer reaches the local server.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if addrs, _ := net.DefaultResolver.LookupHost(ctx, "other.machine."+domain); slices.Contains(addrs, answer.String()) {
		t.Fatalf("after Remove the local server still answers the domain: %v", addrs)
	}
}

// serveA answers every A question with answer until conn closes.
func serveA(conn net.PacketConn, answer netip.Addr) {
	buf := make([]byte, 512)
	for {
		n, from, err := conn.ReadFrom(buf)
		if err != nil {
			return
		}
		var parser dnsmessage.Parser
		header, err := parser.Start(buf[:n])
		if err != nil {
			continue
		}
		question, err := parser.Question()
		if err != nil {
			continue
		}
		reply := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: header.ID, Response: true, Authoritative: true})
		_ = reply.StartQuestions()
		_ = reply.Question(question)
		_ = reply.StartAnswers()
		if question.Type == dnsmessage.TypeA {
			_ = reply.AResource(dnsmessage.ResourceHeader{Name: question.Name, Class: dnsmessage.ClassINET, TTL: 1}, dnsmessage.AResource{A: answer.As4()})
		}
		if out, err := reply.Finish(); err == nil {
			_, _ = conn.WriteTo(out, from)
		}
	}
}
