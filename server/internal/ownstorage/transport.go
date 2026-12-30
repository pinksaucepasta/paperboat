// Package ownstorage is where the server keeps files, its own S3, and how it reaches it: never a customer's bucket.
package ownstorage

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client talks to the server's own S3. With an internal address (host:port, config validation allows only loopback and
// private IPs) every connection goes there over plain HTTP, while the Host header, and so the signature, stay those of the
// public endpoint: a storage service beside the server is public under a name the server itself may not reach. Only the
// server's own calls go through this client; presigned URLs name the public endpoint. It follows no redirect.
func Client(endpoint, internalAddress string, timeout time.Duration) *http.Client {
	client := &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	public, err := url.Parse(strings.TrimSpace(endpoint))
	if internalAddress == "" || err != nil || public.Host == "" {
		return client
	}
	// No proxy: it would carry plain HTTP off this machine's network.
	client.Transport = &internal{public: public.Host, address: internalAddress, direct: &http.Transport{MaxIdleConnsPerHost: 8, IdleConnTimeout: time.Minute}}
	return client
}

type internal struct {
	public, address string
	direct          http.RoundTripper
}

func (t *internal) RoundTrip(r *http.Request) (*http.Response, error) {
	// The endpoint's own host, or a bucket under it (virtual-hosted style).
	if r.URL.Host != t.public && !strings.HasSuffix(r.URL.Host, "."+t.public) {
		return nil, fmt.Errorf("%s is not the server's own storage", r.URL.Host)
	}
	out := r.Clone(r.Context())
	if out.Host == "" {
		out.Host = r.URL.Host
	}
	out.URL.Scheme, out.URL.Host = "http", t.address
	return t.direct.RoundTrip(out)
}
