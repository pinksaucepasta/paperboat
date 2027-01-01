package privateproxyconfig

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

const networksetup = "/usr/sbin/networksetup"

// clearMacPAC takes a PAC address of Paperboat's out of the service named in its argument: networksetup turns a PAC off but
// has no way to remove its address. Through JavaScript for Automation, as pb builds without cgo.
const clearMacPAC = `ObjC.import('Foundation');
ObjC.import('SystemConfiguration');
var signatures = {
  SCPreferencesCreate: ['id', ['void *', 'id', 'id']],
  SCPreferencesLock: ['bool', ['id', 'bool']],
  SCPreferencesCommitChanges: ['bool', ['id']],
  SCPreferencesApplyChanges: ['bool', ['id']],
  SCNetworkSetCopyCurrent: ['id', ['id']],
  SCNetworkSetCopyServices: ['id', ['id']],
  SCNetworkServiceGetName: ['id', ['id']],
  SCNetworkServiceCopyProtocol: ['id', ['id', 'id']],
  SCNetworkProtocolGetConfiguration: ['id', ['id']],
  SCNetworkProtocolSetConfiguration: ['bool', ['id', 'id']]
};
for (var name in signatures) { ObjC.bindFunction(name, signatures[name]); }
function must(done, step) { if (!done) { throw new Error(step + ' failed'); } }
function run(argv) {
  var settings = $.SCPreferencesCreate(null, $('paperboat'), $());
  must($.SCPreferencesLock(settings, true), 'lock'); // released when this process ends
  var services = $.SCNetworkSetCopyServices($.SCNetworkSetCopyCurrent(settings));
  for (var i = 0; i < services.count; i++) {
    var service = services.objectAtIndex(i);
    if (ObjC.unwrap($.SCNetworkServiceGetName(service)) !== argv[0]) { continue; }
    var proxies = $.SCNetworkServiceCopyProtocol(service, $('Proxies'));
    var values = $.NSMutableDictionary.dictionaryWithDictionary($.SCNetworkProtocolGetConfiguration(proxies));
    var pac = ObjC.unwrap(values.objectForKey($('ProxyAutoConfigURLString')));
    if (!/^http:\/\/127\.0\.0\.1:\d+\/proxy-[0-9a-f]{64}\.pac$/.test(pac)) { return; }
    values.removeObjectForKey($('ProxyAutoConfigURLString'));
    must($.SCNetworkProtocolSetConfiguration(proxies, values), 'change');
    must($.SCPreferencesCommitChanges(settings), 'save');
    must($.SCPreferencesApplyChanges(settings), 'apply');
  }
}`

type MacOSAdapter struct {
	runner CommandRunner
	log    io.Writer // nil: os.Stderr
}

func NewMacOSAdapter(runner CommandRunner) *MacOSAdapter { return &MacOSAdapter{runner: runner} }
func (a *MacOSAdapter) Name() string                     { return "macos-networksetup" }

type macState struct {
	Services []macService `json:"services"`
}
type macService struct {
	Name, URL string
	Enabled   bool
	// Static: a web, secure web or SOCKS proxy is on. Read only while the automatic proxy is off.
	Static bool `json:",omitempty"`
}

// foreign reports an auto-proxy the user or their company enabled, even one with no URL, or a fixed proxy, which macOS
// would skip for a PAC. Paperboat never writes such a
// service: replacing it sends the machine DIRECT, which a TLS-inspecting company firewall blocks, and an empty prior
// URL could not be written back. Temporary tunnels there go through that proxy.
func (s macService) foreign() bool {
	return s.Static || s.Enabled && !httptransport.IsOwnPAC(s.URL)
}

func (a *MacOSAdapter) Snapshot(ctx context.Context) (resultValue json.RawMessage, resultErr error) {
	defer protectProxyResult(&resultErr)
	out, err := a.runner.Run(ctx, networksetup, "-listallnetworkservices")
	if err != nil {
		return nil, err
	}
	var state macState
	for _, line := range strings.Split(string(out), "\n") {
		name := strings.TrimSpace(line)
		if name == "" || strings.HasPrefix(name, "An asterisk") || strings.HasPrefix(name, "*") {
			continue
		}
		proxy, err := a.runner.Run(ctx, networksetup, "-getautoproxyurl", name)
		if err != nil {
			return nil, err
		}
		service, err := parseMacProxy(name, string(proxy))
		if err != nil {
			return nil, err
		}
		if !service.Enabled {
			for _, kind := range []string{"-getwebproxy", "-getsecurewebproxy", "-getsocksfirewallproxy"} {
				fixed, err := a.runner.Run(ctx, networksetup, kind, name)
				if err != nil {
					return nil, err
				}
				if strings.Contains("\n"+string(fixed), "\nEnabled: Yes") {
					service.Static = true
					break
				}
			}
		}
		state.Services = append(state.Services, service)
	}
	if len(state.Services) == 0 {
		return nil, fmt.Errorf("%w: no active macOS network services", ErrUnsupported)
	}
	return json.Marshal(state)
}

// Other reports whether the user's or company's proxy is on for every network service.
func (a *MacOSAdapter) Other(raw json.RawMessage) (bool, error) {
	var state macState
	if err := json.Unmarshal(raw, &state); err != nil {
		return false, err
	}
	for _, service := range state.Services {
		if !service.foreign() {
			return false, nil
		}
	}
	return len(state.Services) > 0, nil
}

// managed pairs each service Paperboat manages (by the journal's snapshot) with its state now. A service that is gone
// has nothing to undo, and one added later (a new adapter) was never set.
func (a *MacOSAdapter) managed(ctx context.Context, prior json.RawMessage) ([][2]macService, error) {
	var current, want macState
	if err := json.Unmarshal(prior, &want); err != nil {
		return nil, err
	}
	raw, err := a.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &current); err != nil {
		return nil, err
	}
	now := make(map[string]macService, len(current.Services))
	for _, service := range current.Services {
		now[service.Name] = service
	}
	var pairs [][2]macService
	for _, before := range want.Services {
		if service, present := now[before.Name]; present && !before.foreign() {
			if !before.Enabled && httptransport.IsOwnPAC(before.URL) {
				before.URL = "" // left by Paperboat, not the user's
			}
			pairs = append(pairs, [2]macService{before, service})
		}
	}
	return pairs, nil
}

func parseMacProxy(name, output string) (macService, error) {
	s := macService{Name: name}
	seenURL, seenEnabled := false, false
	for _, line := range strings.Split(output, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "URL":
			s.URL, seenURL = strings.TrimSpace(value), true
			if s.URL == "(null)" {
				s.URL = ""
			}
		case "Enabled":
			seenEnabled = true
			switch strings.TrimSpace(value) {
			case "Yes":
				s.Enabled = true
			case "No":
			default:
				return s, errors.New("unknown auto proxy state")
			}
		}
	}
	if !seenURL || !seenEnabled {
		return s, errors.New("incomplete auto proxy state")
	}
	return s, nil
}

// Install writes only the services the journaled prior says Paperboat manages: a second snapshot could disagree with
// the journal (a company PAC turned off in between) and leave a write that Restore never undoes.
func (a *MacOSAdapter) Install(ctx context.Context, prior json.RawMessage, pac string) (resultErr error) {
	defer protectProxyResult(&resultErr)
	var state macState
	if err := json.Unmarshal(prior, &state); err != nil {
		return err
	}
	var skipped []string
	for _, service := range state.Services {
		if service.foreign() {
			skipped = append(skipped, service.Name)
			continue
		}
		if _, err := a.runner.Run(ctx, networksetup, "-setautoproxyurl", service.Name, pac); err != nil {
			return err
		}
		if _, err := a.runner.Run(ctx, networksetup, "-setautoproxystate", service.Name, "on"); err != nil {
			return err
		}
	}
	if len(skipped) > 0 {
		log := a.log
		if log == nil {
			log = os.Stderr
		}
		// The foreign URL is not logged: it can carry credentials.
		fmt.Fprintf(log, "private temporary tunnel system proxy: company PAC left in place on %s\n", strings.Join(skipped, ", "))
	}
	return nil
}
func (a *MacOSAdapter) Owns(ctx context.Context, prior json.RawMessage, pac string) (resultValue bool, resultErr error) {
	defer protectProxyResult(&resultErr)
	return a.ownsEvery(ctx, prior, func(s macService) bool { return s.Enabled && s.URL == pac })
}

// ownsEvery reports whether every service Paperboat manages satisfies owned; services it left alone at install are
// neither Paperboat's nor drift.
func (a *MacOSAdapter) ownsEvery(ctx context.Context, prior json.RawMessage, owned func(macService) bool) (bool, error) {
	pairs, err := a.managed(ctx, prior)
	if err != nil {
		return false, err
	}
	for _, pair := range pairs {
		if !owned(pair[1]) {
			return false, nil
		}
	}
	return true, nil
}

func (a *MacOSAdapter) Matches(ctx context.Context, want json.RawMessage) (resultValue bool, resultErr error) {
	defer protectProxyResult(&resultErr)
	pairs, err := a.managed(ctx, want)
	if err != nil {
		return false, err
	}
	for _, pair := range pairs {
		expected, current := pair[0], pair[1]
		if current.Enabled != expected.Enabled {
			return false, nil
		}
		// The address of a PAC that is off does nothing, and must not turn a
		// completed restore into a false ownership conflict.
		if expected.Enabled && current.URL != expected.URL {
			return false, nil
		}
	}
	return true, nil
}
func (a *MacOSAdapter) Restore(ctx context.Context, raw json.RawMessage) (resultErr error) {
	defer protectProxyResult(&resultErr)
	pairs, err := a.managed(ctx, raw)
	if err != nil {
		return err
	}
	var result error
	for _, pair := range pairs {
		result = errors.Join(result, a.restoreOne(ctx, pair[0]))
	}
	return result
}
func (a *MacOSAdapter) restoreOne(ctx context.Context, s macService) error {
	var result error
	if s.URL != "" {
		_, err := a.runner.Run(ctx, networksetup, "-setautoproxyurl", s.Name, s.URL)
		result = errors.Join(result, err)
	}
	state := "off"
	if s.Enabled {
		state = "on"
	}
	_, err := a.runner.Run(ctx, networksetup, "-setautoproxystate", s.Name, state)
	if err == nil && s.URL == "" {
		_, err = a.runner.Run(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", clearMacPAC, s.Name)
	}
	return errors.Join(result, err)
}

func (a *MacOSAdapter) OwnsTransition(ctx context.Context, prior json.RawMessage, oldURL, newURL string) (resultValue bool, resultErr error) {
	defer protectProxyResult(&resultErr)
	return a.ownsEvery(ctx, prior, func(s macService) bool { return s.Enabled && (s.URL == oldURL || s.URL == newURL) })
}

func (a *MacOSAdapter) OwnsRestoration(ctx context.Context, prior json.RawMessage, pacURL, previousPACURL string) (resultValue bool, resultErr error) {
	defer protectProxyResult(&resultErr)
	pairs, err := a.managed(ctx, prior)
	if err != nil {
		return false, err
	}
	for _, pair := range pairs {
		p, s := pair[0], pair[1]
		ownedURL := s.URL == pacURL || (previousPACURL != "" && s.URL == previousPACURL)
		priorURL := s.URL == p.URL || (p.URL == "" && ownedURL)
		if s.Enabled == p.Enabled && priorURL {
			continue
		}
		// URL and enablement are separate platform writes during restoration.
		if (!priorURL && !ownedURL) || (!s.Enabled && p.Enabled) {
			return false, nil
		}
	}
	return true, nil
}
