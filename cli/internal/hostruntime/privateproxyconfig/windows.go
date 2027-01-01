package privateproxyconfig

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

// RegistryBackend must be bound to HKCU of a person's account: hostd runs as the enrolled user, whose profile is loaded
// also while nobody is signed in. A process running as SYSTEM or a service account must not write its own HKCU or
// guess a profile.
type RegistryBackend interface {
	PersonalUser(context.Context) (bool, error)
	// OtherProxy reports a manual proxy, or a policy that makes the per-user settings ineffective.
	OtherProxy(context.Context) (bool, error)
	GetAutoConfigURL(context.Context) (RegistryValue, error)
	SetAutoConfigURL(context.Context, RegistryValue) error
	BroadcastInternetSettingsChanged(context.Context) error
}

type RegistryValue struct {
	Exists bool   `json:"exists"`
	Kind   uint32 `json:"kind,omitempty"`
	Data   []byte `json:"data,omitempty"`
}

type windowsState struct {
	RegistryValue
	Other bool `json:"other,omitempty"`
}

// windowsHasPAC: a snapshot with an automatic configuration URL.
func windowsHasPAC(raw json.RawMessage) (bool, error) {
	var state windowsState
	err := json.Unmarshal(raw, &state)
	return state.Exists && len(state.Data) > 0, err
}

type WindowsAdapter struct{ registry RegistryBackend }

func NewWindowsAdapter(registry RegistryBackend) *WindowsAdapter {
	return &WindowsAdapter{registry: registry}
}
func (a *WindowsAdapter) Name() string { return "windows-user-wininet" }
func (a *WindowsAdapter) check(ctx context.Context) error {
	if err := proxyContextError(ctx); err != nil {
		return err
	}
	if a.registry == nil {
		return fmt.Errorf("%w: no user registry backend", ErrUnsupported)
	}
	ok, err := a.registry.PersonalUser(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: this process does not run as a person's account", ErrUnsupported)
	}
	return nil
}
func (a *WindowsAdapter) Snapshot(ctx context.Context) (resultValue json.RawMessage, resultErr error) {
	defer protectProxyResult(&resultErr)
	if err := a.check(ctx); err != nil {
		return nil, err
	}
	v, err := a.registry.GetAutoConfigURL(ctx)
	if err != nil {
		return nil, err
	}
	other, err := a.registry.OtherProxy(ctx)
	if err != nil {
		return nil, err
	}
	return json.Marshal(windowsState{RegistryValue: v, Other: other})
}

// Other reports a manual proxy or proxy policy, or a PAC that is not Paperboat's.
func (a *WindowsAdapter) Other(raw json.RawMessage) (bool, error) {
	var s windowsState
	if err := json.Unmarshal(raw, &s); err != nil {
		return false, err
	}
	return s.Other || s.Exists && len(s.Data) > 0 && !httptransport.IsOwnPAC(string(s.Data)), nil
}

// UsesOwnPAC reports that this user's setting is a PAC of Paperboat's.
func (a *WindowsAdapter) UsesOwnPAC(raw json.RawMessage) (bool, error) {
	var s windowsState
	err := json.Unmarshal(raw, &s)
	return s.Exists && httptransport.IsOwnPAC(string(s.Data)), err
}

func (a *WindowsAdapter) Install(ctx context.Context, _ json.RawMessage, pac string) (resultErr error) {
	defer protectProxyResult(&resultErr)
	if err := a.check(ctx); err != nil {
		return err
	}
	// The first change notice in a profile nobody has signed in to makes WinINET set its own settings up, which drops a
	// value written just before: read it back, and set it a second time.
	for range 2 {
		// REG_SZ is encoded by the backend; Kind 1 mirrors the Windows registry API.
		if err := a.registry.SetAutoConfigURL(ctx, RegistryValue{Exists: true, Kind: 1, Data: []byte(pac)}); err != nil {
			return err
		}
		if err := a.registry.BroadcastInternetSettingsChanged(ctx); err != nil {
			return err
		}
		if owned, err := a.Owns(ctx, nil, pac); err != nil || owned {
			return err
		}
	}
	return errors.New("Windows did not keep the automatic proxy setting")
}
func (a *WindowsAdapter) Owns(ctx context.Context, _ json.RawMessage, pac string) (resultValue bool, resultErr error) {
	defer protectProxyResult(&resultErr)
	if err := a.check(ctx); err != nil {
		return false, err
	}
	v, err := a.registry.GetAutoConfigURL(ctx)
	if err != nil {
		return false, err
	}
	return v.Exists && v.Kind == 1 && string(v.Data) == pac, nil
}

func (a *WindowsAdapter) Matches(ctx context.Context, want json.RawMessage) (resultValue bool, resultErr error) {
	defer protectProxyResult(&resultErr)
	got, err := a.Snapshot(ctx)
	if err != nil {
		return false, err
	}
	var g, w RegistryValue
	if err := json.Unmarshal(got, &g); err != nil {
		return false, err
	}
	if err := json.Unmarshal(want, &w); err != nil {
		return false, err
	}
	return g.Exists == w.Exists && g.Kind == w.Kind && string(g.Data) == string(w.Data), nil
}
func (a *WindowsAdapter) Restore(ctx context.Context, raw json.RawMessage) (resultErr error) {
	defer protectProxyResult(&resultErr)
	if err := a.check(ctx); err != nil {
		return err
	}
	var v RegistryValue
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	if err := a.registry.SetAutoConfigURL(ctx, v); err != nil {
		return err
	}
	return a.registry.BroadcastInternetSettingsChanged(ctx)
}

func (a *WindowsAdapter) OwnsTransition(ctx context.Context, _ json.RawMessage, oldURL, newURL string) (resultValue bool, resultErr error) {
	defer protectProxyResult(&resultErr)
	owned, err := a.Owns(ctx, nil, oldURL)
	if err != nil || owned {
		return owned, err
	}
	return a.Owns(ctx, nil, newURL)
}

func (a *WindowsAdapter) OwnsRestoration(ctx context.Context, prior json.RawMessage, pacURL, previousPACURL string) (resultValue bool, resultErr error) {
	defer protectProxyResult(&resultErr)
	matches, err := a.Matches(ctx, prior)
	if err != nil || matches {
		return matches, err
	}
	if previousPACURL == "" {
		return a.Owns(ctx, nil, pacURL)
	}
	return a.OwnsTransition(ctx, nil, pacURL, previousPACURL)
}
