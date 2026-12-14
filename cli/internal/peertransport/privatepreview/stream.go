// Package privatepreview defines the bounded control preface and byte proxy for
// one private-preview TCP connection.
package privatepreview

import (
	"context"
	"errors"
	"net"
)

var (
	ErrInvalid     = errors.New("invalid private preview stream")
	ErrUnavailable = errors.New("private preview target unavailable")
	magic          = [5]byte{'P', 'B', 'P', 'V', 1}
)

const (
	requestSize  = 7
	statusReady  = 0
	statusFailed = 1
)

type DialContext func(context.Context, string, string) (net.Conn, error)
