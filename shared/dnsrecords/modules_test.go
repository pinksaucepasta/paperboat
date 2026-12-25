package dnsrecords

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// fakeGoDaddy answers like GoDaddy: PUT replaces the records of a name and type, PATCH adds, DELETE deletes all of them.
type fakeGoDaddy struct{ records []goDaddyRecord }

type goDaddyRecord struct {
	Type string `json:"type"`
	Name string `json:"name"`
	Data string `json:"data"`
	TTL  int    `json:"ttl"`
}

func (f *fakeGoDaddy) RoundTrip(r *http.Request) (*http.Response, error) {
	var sent []goDaddyRecord
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			return nil, err
		}
	}
	path := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/domains/example.test/records"), "/")
	if r.Method == http.MethodPut || r.Method == http.MethodDelete {
		f.records = slices.DeleteFunc(f.records, func(o goDaddyRecord) bool { return o.Type == path[1] && o.Name == path[2] })
		for i := range sent {
			sent[i].Type, sent[i].Name = path[1], path[2]
		}
	}
	f.records = append(f.records, sent...)
	status, body := http.StatusOK, []byte("[]")
	switch r.Method {
	case http.MethodGet:
		body, _ = json.Marshal(f.records)
	case http.MethodDelete:
		status, body = http.StatusNoContent, nil
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body))}, nil
}

func atGoDaddy(t *testing.T, company *fakeGoDaddy) *Account {
	usual, wait := http.DefaultTransport, settlePoll
	http.DefaultTransport, settlePoll = company, 0
	t.Cleanup(func() { http.DefaultTransport, settlePoll = usual, wait })
	a, err := Open("godaddy", map[string]string{"api_token": "key:s3cret"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestGoDaddyKeepsTheOtherRecordsOfTheName(t *testing.T) {
	theirs := goDaddyRecord{"TXT", "_acme-challenge", "theirs", 3600}
	company := &fakeGoDaddy{records: []goDaddyRecord{theirs}}
	a := atGoDaddy(t, company)
	if err := a.Add(t.Context(), "example.test", Record{challengeName, "TXT", "ours"}); err != nil || !slices.Equal(company.records, []goDaddyRecord{theirs, {"TXT", "_acme-challenge", "ours", 600}}) {
		t.Fatalf("%v, left %v", err, company.records)
	}
	company.records = []goDaddyRecord{{"TXT", "_acme-challenge", "ours", 600}, {"TXT", "_acme-challenge", "needed 1", 600}, {"TXT", "_acme-challenge", "needed 2", 600}}
	if err := a.Delete(t.Context(), "example.test", Record{challengeName, "TXT", "ours"}, []Record{{challengeName, "TXT", "needed 1"}, {challengeName, "TXT", "needed 2"}}); err != nil || len(company.records) != 2 {
		t.Fatalf("%v, left %v", err, company.records)
	}
	company.records = []goDaddyRecord{theirs}
	if err := a.TestKey(t.Context(), "example.test", "example.test"); err != nil || !slices.Equal(company.records, []goDaddyRecord{theirs}) {
		t.Fatalf("%v, left %v", err, company.records)
	}
}

func TestModulesStayOutOfOurLog(t *testing.T) {
	logger, out, flags := slog.Default(), log.Writer(), log.Flags()
	t.Cleanup(func() { slog.SetDefault(logger); log.SetOutput(out); log.SetFlags(flags) })
	var written bytes.Buffer
	ours := slog.New(slog.NewTextHandler(&written, nil))
	slog.SetDefault(ours)
	log.SetOutput(&written)

	company := &fakeGoDaddy{records: []goDaddyRecord{{"TXT", "@", "a secret record", 600}}}
	if _, err := atGoDaddy(t, company).List(t.Context(), "example.test", "example.test"); err != nil || written.Len() != 0 {
		t.Errorf("%v, the module wrote %q", err, written.String())
	}
	if _, err := Open("linode", map[string]string{"api_token": "1"}, nil); err != nil || slog.Default() != ours {
		t.Errorf("%v, the module's logger is the program's now: %v", err, slog.Default() != ours)
	}
	log.Print("our own line")
	if !strings.Contains(written.String(), "our own line") {
		t.Errorf("our own line is lost: %q", written.String())
	}
}
