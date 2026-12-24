package testutil

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
)

// CloudflareRecord is a record as Cloudflare lists it.
type CloudflareRecord struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	TTL     int    `json:"ttl"`
	Proxied bool   `json:"proxied"`
}

// FakeCloudflare is Cloudflare's API with the one zone example.test, for a client that sends its requests here. Its key is "test-token".
type FakeCloudflare struct {
	Mu       sync.Mutex
	Records  []CloudflareRecord
	Requests []string
	Bodies   []string
	made     int
	// Before answers a request instead of the zone when it returns an answer or an error.
	Before func(*http.Request) (*http.Response, error)
}

// NewFakeCloudflare has no records.
func NewFakeCloudflare() *FakeCloudflare { return &FakeCloudflare{} }

// FakeAnswer is an answer of the DNS company.
func FakeAnswer(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func (f *FakeCloudflare) RoundTrip(r *http.Request) (*http.Response, error) {
	f.Mu.Lock()
	f.Requests = append(f.Requests, r.Method+" "+r.URL.Path)
	before := f.Before
	f.Mu.Unlock()
	if before != nil {
		if answer, err := before(r); answer != nil || err != nil {
			return answer, err
		}
	}
	if r.Header.Get("Authorization") != "Bearer test-token" {
		return FakeAnswer(http.StatusForbidden, `{"success":false,"errors":[{"code":9109,"message":"Invalid access token"}]}`), nil
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/client/v4/zones")
	var result any
	switch {
	case path == "":
		result = []map[string]string{{"id": "zone1", "name": "example.test"}}
	case r.Method == http.MethodGet:
		query, found := r.URL.Query(), []CloudflareRecord{}
		for _, record := range f.Records {
			if name := query.Get("name"); name != "" && name != record.Name || query.Has("type") && query.Get("type") != record.Type ||
				query.Has("content.exact") && query.Get("content.exact") != record.Content || !strings.Contains(record.Content, query.Get("content.contains")) {
				continue
			}
			found = append(found, record)
		}
		result = found
	case r.Method == http.MethodPost:
		body, _ := io.ReadAll(r.Body)
		f.Bodies = append(f.Bodies, string(body))
		var record CloudflareRecord
		if err := json.Unmarshal(body, &record); err != nil {
			return nil, err
		}
		if !strings.HasSuffix(record.Name, "example.test") {
			record.Name += ".example.test"
		}
		if slices.ContainsFunc(f.Records, func(o CloudflareRecord) bool {
			return o.Name == record.Name && o.Type == record.Type && o.Content == record.Content
		}) {
			return FakeAnswer(http.StatusBadRequest, `{"success":false,"errors":[{"code":81058,"message":"An identical record already exists."}]}`), nil
		}
		f.made++
		record.ID = fmt.Sprintf("cf%d", f.made)
		f.Records = append(f.Records, record)
		result = record
	case r.Method == http.MethodDelete:
		id := path[strings.LastIndex(path, "/")+1:]
		i := slices.IndexFunc(f.Records, func(o CloudflareRecord) bool { return o.ID == id })
		if i < 0 {
			return FakeAnswer(http.StatusNotFound, `{"success":false,"errors":[{"code":81044,"message":"Record does not exist."}]}`), nil
		}
		result = f.Records[i]
		f.Records = slices.Delete(f.Records, i, i+1)
	}
	data, err := json.Marshal(map[string]any{"success": true, "result": result, "result_info": map[string]int{"page": 1, "per_page": 100, "total_count": 1}})
	return FakeAnswer(http.StatusOK, string(data)), err
}

// Sent counts the requests of a method; "" counts all.
func (f *FakeCloudflare) Sent(method string) int {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	count := 0
	for _, r := range f.Requests {
		if strings.HasPrefix(r, method) {
			count++
		}
	}
	return count
}

// ForgetRequests starts Sent again at 0.
func (f *FakeCloudflare) ForgetRequests() {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Requests = nil
}

// Put adds a record as its owner does by hand.
func (f *FakeCloudflare) Put(kind, name, content string) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.made++
	f.Records = append(f.Records, CloudflareRecord{ID: fmt.Sprintf("cf%d", f.made), Type: kind, Name: name, Content: content, TTL: 60})
}

// Values are the records of a name, each as "TYPE value".
func (f *FakeCloudflare) Values(name string) []string {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	values := []string{}
	for _, r := range f.Records {
		if r.Name == name {
			values = append(values, r.Type+" "+strings.Trim(r.Content, `"`))
		}
	}
	return values
}
