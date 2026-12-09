//go:build windows

package hostservice

import (
	"context"
	"errors"
)

// What stays of the Windows host service after P6 (the PaperboatHost service, its pipe and client are deleted):
// the keep-awake applier and PaperboatSshd's authorized keys, used by paperboatd (hostruntimecmd/paperboatd_windows.go).

const (
	AllowSleep = "allow_sleep"
	KeepAwake  = "keep_awake"
)

var (
	ErrInvalidConfig  = errors.New("invalid host-service configuration")
	ErrInvalidRequest = errors.New("invalid host-service request")
)

type Applier interface {
	Apply(context.Context, string) error
	Close(context.Context) error
}
