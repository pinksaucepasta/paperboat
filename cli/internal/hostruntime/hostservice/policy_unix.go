//go:build darwin || linux

// Package hostservice on Unix is paperboatd's keep-awake applier (systemd-inhibit, the macOS power settings) and the
// host child's pipe to paperboatd. The root host service, its socket and its protocol are gone.
package hostservice

import (
	"context"
	"errors"
)

const (
	AllowSleep = "allow_sleep"
	KeepAwake  = "keep_awake"
)

var ErrInvalidConfig = errors.New("invalid keep-awake configuration")

// Applier keeps the computer awake (KeepAwake) or lets it sleep (AllowSleep); Close releases what it holds.
type Applier interface {
	Apply(context.Context, string) error
	Close(context.Context) error
}
