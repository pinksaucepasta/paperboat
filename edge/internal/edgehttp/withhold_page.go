package edgehttp

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/pinksaucepasta/paperboat/edge/internal/route"
)

/*
 * A public link whose owner saved a list of people: page loads sign in (pageLoad), everything else passes. A client
 * says itself whether it loads a page, so a visitor who is not on the list could ask for the page as an API client
 * does. The answer decides that case: a page is not handed to a GET request that did not sign in, whatever its headers
 * say. The other answers (JSON, plain text, scripts, files, and every answer to a POST) stay public, as the owner chose
 * a public link: only a private link closes those.
 */

// withholdPageKey holds, for a request that passed without a sign-in, the check whether it carries one after all.
type withholdPageKey struct{}

var errPageWithheld = errors.New("the page is for the people its owner chose")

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
	if request.Method == http.MethodPost || request.Method == http.MethodPut || request.Method == http.MethodPatch || request.Method == http.MethodDelete || request.Method == http.MethodOptions || request.Method == http.MethodHead {
		return false
	}
	if response.StatusCode < 200 || response.StatusCode > 299 || response.StatusCode == http.StatusNoContent || response.Body == nil {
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
		return kind != "" || err != nil
	}
	reader := bufio.NewReaderSize(response.Body, 512)
	response.Body = struct {
		io.Reader
		io.Closer
	}{reader, response.Body}
	for size := 1; size <= 512; size++ {
		start, err := reader.Peek(size)
		text := bytes.TrimLeft(bytes.TrimPrefix(start, []byte("\xef\xbb\xbf")), " \t\r\n\f\x00")
		if len(text) > 0 && (text[0] != 0xef || len(text) >= 3) { // 0xef may start a byte order mark
			return text[0] == '<'
		}
		if err != nil {
			return false
		}
	}
	return true
}
