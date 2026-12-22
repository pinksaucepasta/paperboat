package inspector

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"

	"golang.org/x/net/http/httpguts"
)

// ReplayEdit changes the retained request before it is sent again. Whatever it
// leaves out is sent as captured. It never changes where the request goes: the
// service, the Host and the forwarding headers stay those of the capture.
type ReplayEdit struct {
	Method string
	// Path is the origin-form target, with its query.
	Path string
	// Headers replaces the named headers; an empty list removes one.
	Headers map[string][]string
	Body    *[]byte
}

// fingerprint tells one edit from another under the same idempotency key.
func (e *ReplayEdit) fingerprint() string {
	if e == nil {
		return ""
	}
	encoded, _ := json.Marshal(e)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// fixedReplayHeader reports a header an edit may not set: the ones that name the
// visitor or the public address (the edge wrote them) and the ones the transport writes.
func fixedReplayHeader(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case "host", "forwarded", "x-real-ip", "content-length", "connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade":
		return true
	}
	return strings.HasPrefix(lower, "x-forwarded-") || strings.HasPrefix(lower, "x-paperboat-") || strings.HasPrefix(lower, "paperboat-")
}

// apply returns the edited request. header is changed in place.
func (e *ReplayEdit) apply(method, requestURI string, header http.Header, body []byte, prefix string) (string, string, []byte, error) {
	if e.Method != "" {
		method = strings.ToUpper(e.Method)
	}
	if e.Path != "" {
		if len(e.Path) > URLMaxBytes || !strings.HasPrefix(e.Path, "/") || strings.HasPrefix(e.Path, "//") {
			return "", "", nil, &IneligibleError{Reason: "edit_path"}
		}
		target, err := url.ParseRequestURI(e.Path)
		if err != nil || strings.Contains(e.Path, "#") {
			return "", "", nil, &IneligibleError{Reason: "edit_path"}
		}
		if !insidePrefix(target.Path, prefix) {
			return "", "", nil, &IneligibleError{Reason: "edit_path_outside"}
		}
		requestURI = target.RequestURI()
	}
	if len(e.Headers) > MaxHeadersPerDirection {
		return "", "", nil, &IneligibleError{Reason: "edit_header"}
	}
	for name, values := range e.Headers {
		if !httpguts.ValidHeaderFieldName(name) || fixedReplayHeader(name) || slices.ContainsFunc(values, func(value string) bool {
			return len(value) > 8192 || !httpguts.ValidHeaderFieldValue(value)
		}) {
			return "", "", nil, &IneligibleError{Reason: "edit_header"}
		}
	}
	if e.Body != nil {
		if len(*e.Body) > RawMaxBytes {
			return "", "", nil, &IneligibleError{Reason: "raw_too_large"}
		}
		// A viewer edits the decoded body, so it is no longer in the captured encoding.
		body = *e.Body
		header.Del("Content-Encoding")
	}
	for name, values := range e.Headers {
		header.Del(name)
		for _, value := range values {
			header.Add(name, value)
		}
	}
	return method, requestURI, body, nil
}

// insidePrefix keeps an edited path on the captured route: another path of the
// same hostname may belong to a route with other viewers. Dot segments and
// backslashes, which a service may resolve itself, count as what they resolve to.
func insidePrefix(requestPath, prefix string) bool {
	if prefix == "" || prefix == "/" {
		return true
	}
	prefix = strings.TrimSuffix(prefix, "/")
	clean := path.Clean(strings.ReplaceAll(requestPath, `\`, "/"))
	return clean == prefix || strings.HasPrefix(clean, prefix+"/")
}

// rawRequest writes a request the way parseRawRequest reads it.
func rawRequest(method, requestURI string, header http.Header, body []byte) []byte {
	var raw bytes.Buffer
	raw.WriteString(method + " " + requestURI + " HTTP/1.1\r\n")
	_ = header.Write(&raw)
	raw.WriteString("\r\n")
	raw.Write(body)
	return raw.Bytes()
}

// editedURL is the captured URL with another target.
func editedURL(captured, requestURI string) string {
	base, err := url.Parse(captured)
	if err != nil {
		return requestURI
	}
	target, err := url.ParseRequestURI(requestURI)
	if err != nil {
		return captured
	}
	target.Scheme, target.Host = base.Scheme, base.Host
	return target.String()
}
