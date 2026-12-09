package privateproxyconfig

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

const networksetup = "/usr/sbin/networksetup"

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
}

// ownPAC is the one URL the guard installs (machineguard PreviewPACURL); any other PAC, even on the guard's own port, is
// the user's or their company's.
var ownPAC = url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(httptransport.PreviewPACPort)), Path: httptransport.PreviewPACPath}

// foreign reports a PAC the user or their company enabled. Paperboat never writes such a service: replacing it sends
// the machine DIRECT, which a TLS-inspecting company firewall blocks. Previews there go through that proxy.
func (s macService) foreign() bool {
	if !s.Enabled || s.URL == "" {
		return false
	}
	u, err := url.Parse(s.URL)
	return err != nil || *u != ownPAC // whole parsed URL: userinfo, query or fragment make it foreign
}

// priorForeign maps each service name to whether Paperboat left it alone at install.
func priorForeign(prior json.RawMessage) (map[string]bool, error) {
	var state macState
	if err := json.Unmarshal(prior, &state); err != nil {
		return nil, err
	}
	skipped := make(map[string]bool, len(state.Services))
	for _, s := range state.Services {
		skipped[s.Name] = s.foreign()
	}
	return skipped, nil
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
		state.Services = append(state.Services, service)
	}
	if len(state.Services) == 0 {
		return nil, fmt.Errorf("%w: no active macOS network services", ErrUnsupported)
	}
	return json.Marshal(state)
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

func (a *MacOSAdapter) Install(ctx context.Context, pac string) (resultErr error) {
	defer protectProxyResult(&resultErr)
	raw, err := a.Snapshot(ctx)
	if err != nil {
		return err
	}
	var state macState
	if err := json.Unmarshal(raw, &state); err != nil {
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
		fmt.Fprintf(log, "private preview system proxy: company PAC left in place on %s\n", strings.Join(skipped, ", "))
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
	skipped, err := priorForeign(prior)
	if err != nil {
		return false, err
	}
	raw, err := a.Snapshot(ctx)
	if err != nil {
		return false, err
	}
	var state macState
	if err := json.Unmarshal(raw, &state); err != nil {
		return false, err
	}
	for _, service := range state.Services {
		if !skipped[service.Name] && !owned(service) {
			return false, nil
		}
	}
	return len(state.Services) > 0, nil
}

func (a *MacOSAdapter) Matches(ctx context.Context, want json.RawMessage) (resultValue bool, resultErr error) {
	defer protectProxyResult(&resultErr)
	got, err := a.Snapshot(ctx)
	if err != nil {
		return false, err
	}
	var gotState, wantState macState
	if err := errors.Join(json.Unmarshal(got, &gotState), json.Unmarshal(want, &wantState)); err != nil {
		return false, err
	}
	if len(gotState.Services) != len(wantState.Services) {
		return false, nil
	}
	for index := range gotState.Services {
		current, expected := gotState.Services[index], wantState.Services[index]
		if current.Name != expected.Name {
			return false, nil
		}
		if expected.foreign() {
			continue
		}
		if current.Enabled != expected.Enabled {
			return false, nil
		}
		// macOS retains the last PAC URL after auto-proxy is disabled. The URL
		// is operationally irrelevant while disabled and must not turn a
		// completed restore into a false ownership conflict.
		if expected.Enabled && current.URL != expected.URL {
			return false, nil
		}
	}
	return true, nil
}
func (a *MacOSAdapter) Restore(ctx context.Context, raw json.RawMessage) (resultErr error) {
	defer protectProxyResult(&resultErr)
	var state macState
	if err := json.Unmarshal(raw, &state); err != nil {
		return err
	}
	if len(state.Services) == 0 {
		return errors.New("invalid macOS proxy snapshot")
	}
	var result error
	for _, s := range state.Services {
		if !s.foreign() {
			result = errors.Join(result, a.restoreOne(ctx, s))
		}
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
	return errors.Join(result, err)
}

func (a *MacOSAdapter) OwnsTransition(ctx context.Context, prior json.RawMessage, oldURL, newURL string) (resultValue bool, resultErr error) {
	defer protectProxyResult(&resultErr)
	return a.ownsEvery(ctx, prior, func(s macService) bool { return s.Enabled && (s.URL == oldURL || s.URL == newURL) })
}

func (a *MacOSAdapter) OwnsRestoration(ctx context.Context, prior json.RawMessage, pacURL, previousPACURL string) (resultValue bool, resultErr error) {
	defer protectProxyResult(&resultErr)
	raw, err := a.Snapshot(ctx)
	if err != nil {
		return false, err
	}
	var current, want macState
	if err := errors.Join(json.Unmarshal(raw, &current), json.Unmarshal(prior, &want)); err != nil {
		return false, err
	}
	if len(current.Services) != len(want.Services) {
		return false, nil
	}
	for i, s := range current.Services {
		p := want.Services[i]
		if s.Name != p.Name {
			return false, nil
		}
		if p.foreign() {
			continue
		}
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
