//go:build !windows

package daemoncmd

func enterWindowsConfigService(string) (bool, error) { return false, nil }

func resolveWindowsConfigStateRoot(stateRoot string) (string, error) { return stateRoot, nil }
