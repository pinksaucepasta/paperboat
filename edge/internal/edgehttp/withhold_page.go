package edgehttp

import (
	"bufio"
	"bytes"
	"io"
	"mime"
	"net/http"

	"github.com/pinksaucepasta/paperboat/edge/internal/route"
)

/*
 * A public link whose owner saved a list of people: page loads sign in (pageLoad), everything else passes. A client
 * says itself whether it loads a page, so a visitor who is not on the list could ask for the page as an API client
 * does. The answer decides that case: a page is not handed to a request that did not sign in, whatever its headers or
 * method say, a WebSocket handshake included. The other answers (JSON, plain text, scripts, files, and every answer to a
 * POST, which is what webhooks send) stay public, as the owner chose a public link: only a private link closes those.
 */

// withholdPageKey holds, for a request that passed without a sign-in, the check whether it carries one after all.
type withholdPageKey struct{}

// pageWithheld answers for a page that is only for the people its owner chose. The status is the one the visitor gets:
// an API client still reads the app's own 404 or 500.
type pageWithheld int

func (pageWithheld) Error() string { return "the page is for the people its owner chose" }

// withheldPage is the refusal of response when it is a page the visitor may not open, or nil.
func withheldPage(routeListed func(host, routeID string) bool, request *http.Request, response *http.Response) error {
	signedIn, listed := request.Context().Value(withholdPageKey{}).(func() bool)
	if !listed {
		// The owner may have made the link public with a list while this request was on its way: the route was read
		// before, the list only now. Whoever signs in asks again.
		match, ok := RouteMatchFromContext(request.Context())
		open, _ := request.Context().Value(openAppKey{}).(bool)
		if !ok || !open || !routeListed(request.Header.Get("X-Forwarded-Host"), ruleRouteID(match.Rule)) {
			return nil
		}
		signedIn = func() bool { return false }
	}
	if !isPage(request, response) || signedIn() {
		return nil
	}
	if response.StatusCode >= 400 {
		return pageWithheld(response.StatusCode)
	}
	return pageWithheld(http.StatusUnauthorized)
}

// openAppKey marks a request that passed as a public link's non-page request, with no list known at the time.
type openAppKey struct{}

// signedInCheck asks control whether the request's own cookie or access token admits it, as a page load's does. It
// runs only when the app answers with a page, on a copy taken before the credentials are stripped.
func (p *Policy) signedInCheck(r *http.Request, matched route.RouteMatch) func() bool {
	copied := r.Clone(r.Context())
	matched.Rule.AccessMode = "private"
	return func() bool {
		if p.config.BrowserAccess == nil {
			return false
		}
		_, finish, ok := p.config.BrowserAccess.authorize(discardResponse{}, copied, matched)
		finish()
		return ok
	}
}

// discardResponse drops the refusal page of a check whose caller writes its own.
type discardResponse struct{}

func (discardResponse) Header() http.Header         { return http.Header{} }
func (discardResponse) Write(b []byte) (int, error) { return len(b), nil }
func (discardResponse) WriteHeader(int)             {}

// isPage reports an answer a browser would show as a page: HTML that starts with markup. The short text a webhook
// verification gets back passes, although many frameworks call it text/html. What cannot be looked into (a compressed
// answer, several byte ranges, a later part of a page) counts as a page.
func isPage(request *http.Request, response *http.Response) bool {
	if request.Method == http.MethodPost || request.Method == http.MethodHead || response.Body == nil {
		return false
	}
	switch status := response.StatusCode; {
	case status < 200 || status == http.StatusNoContent || status >= 300 && status < 400:
		return false
	case status == http.StatusUnauthorized || status == http.StatusProxyAuthRequired: // the app's own sign-in challenge
		return false
	}
	kind, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	switch {
	case kind == "multipart/byteranges":
		return true
	case kind != "text/html" && kind != "application/xhtml+xml" && kind != "" && err == nil:
		return false
	}
	if response.StatusCode == http.StatusPartialContent || response.Header.Get("Content-Encoding") != "" {
		return true
	}
	reader := bufio.NewReaderSize(response.Body, 512)
	response.Body = struct {
		io.Reader
		io.Closer
	}{reader, response.Body}
	for size := 1; size <= 512; size++ {
		start, err := reader.Peek(size)
		if bytes.HasPrefix(start, []byte("\xff\xfe")) || bytes.HasPrefix(start, []byte("\xfe\xff")) {
			return true // UTF-16
		}
		text := bytes.TrimLeft(bytes.TrimPrefix(start, []byte("\xef\xbb\xbf")), " \t\r\n\f\x00")
		if len(text) > 0 && (text[0] < 0xef || len(text) >= 3) { // may be the start of a byte order mark
			return text[0] == '<'
		}
		if err != nil {
			return false
		}
	}
	return true
}
