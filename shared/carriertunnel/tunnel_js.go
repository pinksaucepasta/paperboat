//go:build js

package carriertunnel

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
)

// A browser (the terminal's WebAssembly build) has no proxy, no raw dial and no client certificate to hide: it never
// uses the fallback, so Dial only reports that. The real dial is tunnel.go.
type DialConfig struct {
	URL   string
	Proxy func(*http.Request) (*url.URL, error)
	TLS   *tls.Config
}

// ErrUnsupported is what Dial returns in a browser build.
var ErrUnsupported = errors.New("the carrier tunnel is not available in a browser")

func Dial(context.Context, DialConfig) (net.Conn, error) { return nil, ErrUnsupported }
