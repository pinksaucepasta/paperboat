package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
)

// Captures as HAR 1.2, the same file the console exports (console/lib/inspector/har.ts), held to it by
// testdata/inspector_shared.json.
var (
	secretHeader       = regexp.MustCompile(`(?i)authorization|cookie|signature|token|secret|passw|api[-_]?key`)
	secretParameter    = regexp.MustCompile(`(?i)token|passw|secret|signature|(^|[^a-z])sig$|key$|(^|[^a-z])key[^a-z]|key[-_]?id`)
	addressCredentials = regexp.MustCompile(`://[^/?#\s]*@`)
	addressParameter   = regexp.MustCompile(`([?&#])([^=&#\s]+)=([^&#\s]*)`)
	nestedParameter    = regexp.MustCompile(`[?&#]([^=?&#\s]+)=`)
	encodedASCII       = regexp.MustCompile(`(?i)%[0-7][0-9a-f]`)
)

type harPair struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type harBody struct {
	MimeType string `json:"mimeType"`
	Text     string `json:"text"`
	// HAR has no place for a binary request body; an underscore marks what it does not define.
	Encoding string `json:"_encoding,omitempty"`
	Comment  string `json:"comment,omitempty"`
}

type harContent struct {
	Size     int64  `json:"size"`
	MimeType string `json:"mimeType"`
	Text     string `json:"text,omitempty"`
	Encoding string `json:"encoding,omitempty"`
	Comment  string `json:"comment,omitempty"`
}

type harMessage struct {
	HTTPVersion string    `json:"httpVersion"`
	Cookies     []harPair `json:"cookies"`
	Headers     []harPair `json:"headers"`
	HeadersSize int       `json:"headersSize"`
	BodySize    int64     `json:"bodySize"`
}

type harRequest struct {
	Method string `json:"method"`
	URL    string `json:"url"`
	harMessage
	QueryString []harPair `json:"queryString"`
	PostData    *harBody  `json:"postData,omitempty"`
}

type harResponse struct {
	Status     int    `json:"status"`
	StatusText string `json:"statusText"`
	harMessage
	Content     harContent `json:"content"`
	RedirectURL string     `json:"redirectURL"`
}

type harEntry struct {
	StartedDateTime string           `json:"startedDateTime"`
	Time            int64            `json:"time"`
	Request         harRequest       `json:"request"`
	Response        harResponse      `json:"response"`
	Cache           struct{}         `json:"cache"`
	Timings         map[string]int64 `json:"timings"`
	Comment         string           `json:"comment,omitempty"`
}

type harLog struct {
	Version string            `json:"version"`
	Creator map[string]string `json:"creator"`
	Entries []harEntry        `json:"entries"`
	Comment string            `json:"comment,omitempty"`
}

type harFile struct {
	Log harLog `json:"log"`
}

// decodedASCII undoes one percent-encoding. Names, separators and "://" are ASCII; other bytes stay, so a bad one
// cannot hide the rest.
func decodedASCII(text string) string {
	return encodedASCII.ReplaceAllStringFunc(text, func(code string) string {
		char, _ := strconv.ParseUint(code[1:], 16, 8)
		return string(rune(char))
	})
}

// hasSecret is whether a parameter's value is an address with a secret in it, however often it was encoded.
func hasSecret(value string) bool {
	for range 5 {
		if addressCredentials.MatchString(value) {
			return true
		}
		for _, part := range nestedParameter.FindAllStringSubmatch(value, -1) {
			if secretParameter.MatchString(decodedASCII(part[1])) {
				return true
			}
		}
		decoded := decodedASCII(value)
		if decoded == value {
			return false
		}
		value = decoded
	}
	return true // encoded more often than any address is
}

// withoutSecrets takes the values of tokens, passwords, secrets and keys, and a sign-in before the host, out of the
// addresses in a text. A parameter that is itself an address with one of these is taken out whole.
func withoutSecrets(text string) string {
	text = addressCredentials.ReplaceAllString(text, "://")
	return addressParameter.ReplaceAllStringFunc(text, func(all string) string {
		part := addressParameter.FindStringSubmatch(all)
		if !secretParameter.MatchString(decodedASCII(part[2])) && !hasSecret(part[3]) {
			return all
		}
		return part[1] + part[2] + "=removed"
	})
}

func harBodyComment(state string, size int64, text string) string {
	switch {
	case state == "truncated" && text != "":
		return "Only the start of the body was kept."
	case size > 0 && text == "":
		return "The body was not kept."
	}
	return ""
}

func captureHeader(headers map[string][]string, name string) string {
	for each, values := range headers {
		if strings.EqualFold(each, name) && len(values) > 0 {
			return values[0]
		}
	}
	return ""
}

func captureHAREntry(record inspectorCapture, secrets bool) harEntry {
	clean := withoutSecrets
	if secrets {
		clean = func(text string) string { return text }
	}
	message := func(headers map[string][]string, size int64) harMessage {
		out := harMessage{HTTPVersion: "HTTP/1.1", Cookies: []harPair{}, Headers: []harPair{}, HeadersSize: -1, BodySize: size}
		names := make([]string, 0, len(headers))
		for name := range headers {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			if !secrets && secretHeader.MatchString(name) {
				continue
			}
			for _, value := range headers[name] {
				out.Headers = append(out.Headers, harPair{Name: name, Value: clean(value)})
			}
		}
		return out
	}
	address := clean(publicCaptureURL(record))
	started, finished := record.StartedAt.UnixMilli(), record.FinishedAt.UnixMilli()
	answered := finished
	if record.RespondedAt != nil {
		answered = record.RespondedAt.UnixMilli()
	}
	entry := harEntry{
		StartedDateTime: record.StartedAt.UTC().Format(time.RFC3339Nano),
		Time:            finished - started,
		Request:         harRequest{Method: record.Method, URL: address, harMessage: message(record.RequestHeaders, record.RequestBytes), QueryString: harQuery(address)},
		Response: harResponse{
			Status:     record.ResponseStatus,
			harMessage: message(record.ResponseHeaders, record.ResponseBytes),
			Content: harContent{Size: record.ResponseBytes, MimeType: captureHeader(record.ResponseHeaders, "Content-Type"), Text: record.ResponseBody,
				Encoding: record.ResponseBodyEnc, Comment: harBodyComment(record.ResponseBodyState, record.ResponseBytes, record.ResponseBody)},
			RedirectURL: clean(captureHeader(record.ResponseHeaders, "Location")),
		},
		Timings: map[string]int64{"send": 0, "wait": answered - started, "receive": finished - answered},
	}
	if record.RequestBytes > 0 {
		entry.Request.PostData = &harBody{MimeType: captureHeader(record.RequestHeaders, "Content-Type"), Text: record.RequestBody,
			Encoding: record.RequestBodyEnc, Comment: harBodyComment(record.RequestBodyState, record.RequestBytes, record.RequestBody)}
	}
	if record.ResponseStatus == 0 {
		entry.Comment = "No answer: " + cmp.Or(record.ErrorCode, "unknown")
	}
	return entry
}

func harQuery(address string) []harPair {
	pairs := []harPair{}
	address, _, _ = strings.Cut(address, "#")
	_, query, _ := strings.Cut(address, "?")
	for part := range strings.SplitSeq(query, "&") {
		if part == "" {
			continue
		}
		name, value, _ := strings.Cut(part, "=")
		for _, text := range []*string{&name, &value} {
			if decoded, err := url.QueryUnescape(*text); err == nil {
				*text = decoded
			}
		}
		pairs = append(pairs, harPair{Name: name, Value: value})
	}
	return pairs
}

// captureHAR is the captures as one HAR file, oldest first. secrets leaves in what is otherwise removed.
func captureHAR(records []inspectorCapture, version string, secrets bool) harFile {
	log := harLog{Version: "1.2", Creator: map[string]string{"name": "Paperboat", "version": version}, Entries: []harEntry{}}
	if !secrets {
		log.Comment = "Sign-in, cookie and signature headers and secrets in addresses were removed. Bodies are as captured."
	}
	for _, record := range slices.SortedStableFunc(slices.Values(records), func(a, b inspectorCapture) int { return a.StartedAt.Compare(b.StartedAt) }) {
		log.Entries = append(log.Entries, captureHAREntry(record, secrets))
	}
	return harFile{Log: log}
}

// writeCaptureHAR writes the file for its owner only: bodies can carry what the headers no longer do. A write that fails
// leaves a file that was there as it was.
func writeCaptureHAR(path string, records []inspectorCapture, secrets bool) error {
	content, err := json.MarshalIndent(captureHAR(records, buildinfo.Version, secrets), "", "  ")
	if err != nil {
		return err
	}
	if path, err = filepath.Abs(path); err != nil {
		return err
	}
	// The folder may be behind a link (macOS's /tmp is); the file itself may not be one.
	folder, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return err
	}
	err = atomicfile.Write(filepath.Join(folder, filepath.Base(path)), append(content, '\n'), atomicfile.CurrentOwnerOptions(0o600))
	// Its own words don't say what went wrong.
	if failed := (*atomicfile.Error)(nil); errors.As(err, &failed) {
		return failed.Err
	}
	return err
}
