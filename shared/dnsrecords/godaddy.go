package dnsrecords

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/libdns/godaddy"
	"github.com/libdns/libdns"
)

// statusError is a refusal that failure() reads the HTTP status from.
type statusError int

func (s statusError) Error() string       { return fmt.Sprintf("status %d", int(s)) }
func (s statusError) HTTPStatusCode() int { return int(s) }

// goDaddy adds records with GoDaddy's own call for that. The module writes the whole set of a name and type for each record, so the
// others of the set are lost, and it cannot write a set of several.
type goDaddy struct{ *godaddy.Provider }

func (g goDaddy) AppendRecords(ctx context.Context, zone string, records []libdns.Record) ([]libdns.Record, error) {
	type added struct {
		Data string `json:"data"`
		Name string `json:"name"`
		TTL  int    `json:"ttl"`
		Type string `json:"type"`
	}
	var body []added
	for _, r := range records {
		rr := r.RR()
		body = append(body, added{Data: rr.Data, Name: rr.Name, TTL: int(rr.TTL / time.Second), Type: rr.Type})
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPatch, "https://api.godaddy.com/v1/domains/"+url.PathEscape(strings.TrimSuffix(zone, "."))+"/records", bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "sso-key "+g.APIToken)
	request.Header.Set("Content-Type", "application/json")
	response, err := (&http.Client{}).Do(request)
	if err != nil {
		return nil, err
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, statusError(response.StatusCode)
	}
	return records, nil
}
