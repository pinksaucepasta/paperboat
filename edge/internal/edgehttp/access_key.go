package edgehttp

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"
)

/*
 * An access key lets a script, app or webhook sender use a link that is not open to anyone, without a sign-in. It comes
 * in a header, or in the link for senders that cannot set one (prior art: Vercel's protection bypass). It never opens a
 * page load in a browser: that signs in, so a link with a key is no way around a link's people.
 */
const (
	accessKeyHeader    = "Paperboat-Access-Token"
	accessKeyParameter = "paperboat-access-token"
	// closedLinkRecheck is how often a request admitted while its public link was open asks whether it still is.
	closedLinkRecheck = 5 * time.Second
)

type accessKeysContextKey struct{}

// accessKeys are the keys a request came with. More than one, or a malformed one, is refused by invalidCredentials.
type accessKeys struct {
	values []string
	inLink bool
}

func requestAccessKeys(ctx context.Context) accessKeys {
	keys, _ := ctx.Value(accessKeysContextKey{}).(accessKeys)
	return keys
}

// takeAccessKeys removes the access keys from the request, for every reader after it, and keeps them in its context. A page
// load drops them; one whose address carries a key is sent to the clean address, so no page's address or Referer has it.
// It reports whether the request goes on.
func takeAccessKeys(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	keys := accessKeys{values: r.Header.Values(accessKeyHeader)}
	r.Header.Del(accessKeyHeader)
	if query, found := cutAccessKeys(r.URL.RawQuery); len(found) > 0 {
		r.URL.RawQuery = query
		r.RequestURI = r.URL.RequestURI()
		keys.values, keys.inLink = append(keys.values, found...), true
	}
	if len(keys.values) == 0 {
		return r, true
	}
	if !pageLoad(r) || !readsOnly(r) && r.Header.Get("Sec-Fetch-Mode") == "" && r.Header.Get("Sec-Fetch-Dest") == "" {
		return r.WithContext(context.WithValue(r.Context(), accessKeysContextKey{}, keys)), true
	}
	if target := r.URL.RequestURI(); keys.inLink && readsOnly(r) && safeBrowserReturn(target) {
		browserSecurityHeaders(w)
		w.Header().Set("Location", target)
		w.WriteHeader(http.StatusSeeOther)
		return r, false
	}
	return r, true
}

func readsOnly(r *http.Request) bool {
	return r.Method == http.MethodGet || r.Method == http.MethodHead
}

// cutAccessKeys takes the access key parameters out of a query and leaves the rest byte for byte (apps sign queries).
func cutAccessKeys(query string) (string, []string) {
	var kept, found []string
	for part := range strings.SplitSeq(query, "&") {
		name, value, _ := strings.Cut(part, "=")
		if name, err := url.QueryUnescape(name); err != nil || !strings.EqualFold(name, accessKeyParameter) {
			kept = append(kept, part)
			continue
		}
		if plain, err := url.QueryUnescape(value); err == nil {
			value = plain
		}
		found = append(found, value)
	}
	return strings.Join(kept, "&"), found
}

// corsPreflightKey marks a browser's CORS preflight that passed a closed link: it never carries a sign-in or a header, so
// it is let through, and only the app's headers answer it (dropPreflightBody).
type corsPreflightKey struct{}

func corsPreflight(r *http.Request) bool {
	return r.Method == http.MethodOptions && r.Header.Get("Origin") != "" && r.Header.Get("Access-Control-Request-Method") != ""
}

// dropPreflightBody keeps an app that answers OPTIONS like GET from showing its content to someone who did not sign in.
func dropPreflightBody(request *http.Request, response *http.Response) {
	if preflight, _ := request.Context().Value(corsPreflightKey{}).(bool); !preflight || response.Body == nil {
		return
	}
	_ = response.Body.Close()
	response.Body, response.ContentLength, response.TransferEncoding = http.NoBody, 0, nil
	response.Header.Set("Content-Length", "0")
	response.Header.Del("Content-Encoding")
	response.Header.Del("Trailer")
	response.Trailer = nil
}

// endWhenClosed ends a request that was admitted on an open public link once closed reports that the link is not open to
// anyone any more; without it an open WebSocket or event stream would outlive the change.
func endWhenClosed(ctx context.Context, cancel context.CancelFunc, every time.Duration, closed func() bool) {
	timer := time.AfterFunc(every, func() {
		switch {
		case ctx.Err() != nil:
		case closed():
			cancel()
		default:
			endWhenClosed(ctx, cancel, every, closed)
		}
	})
	context.AfterFunc(ctx, func() { timer.Stop() })
}
