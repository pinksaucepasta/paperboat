//go:build linux || windows

package machineguard

import (
	"context"
	"errors"
)

var applySSHSources = func(context.Context, Config, map[string]bool) error {
	return errors.New("managed SSH needs no source addresses here: this system routes all of 127/8")
}
