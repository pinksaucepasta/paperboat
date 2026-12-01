// Package externalhttp owns the process transport for hosts other than the control plane: a team's
// storage bucket and Git hosts. It carries paperboat/<version> as User-Agent, the system proxy, and
// bounded dial, TLS and response-header timeouts, which the standard library's default transport lacks. Callers bound the
// whole transfer with their request context; there is no client timeout, so large uploads are not cut.
package externalhttp

import (
	"net/http"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

var (
	once      sync.Once
	transport http.RoundTripper
)

// Transport returns the shared transport. It is safe for concurrent use.
func Transport() http.RoundTripper {
	once.Do(func() { transport = newTransport() })
	return transport
}

func newTransport() http.RoundTripper {
	config := httptransport.DevelopmentConfig()
	config.UserAgent = "paperboat/" + buildinfo.Version
	t, err := httptransport.New(config)
	if err != nil {
		panic(err) // the development config is static; a failure is a programming error
	}
	return t
}
