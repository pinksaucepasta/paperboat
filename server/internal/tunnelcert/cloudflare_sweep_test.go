package tunnelcert

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// A challenge record whose cleanup failed (or never ran) is deleted by the next sweep once it is older than
// the age; fresh records and names outside the write base stay. A failed delete is reported and retried.
func TestCloudflareSweepStaleDeletesOnlyOldChallengeRecords(t *testing.T) {
	old, fresh := time.Now().Add(-2*time.Hour).UTC().Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339)
	var mu sync.Mutex
	var deleted []string
	failDelete := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), `"comment":"`+challengeComment+`"`) {
				t.Errorf("Present did not mark its record: %s", body)
			}
			_, _ = w.Write([]byte(`{"success":true,"result":{"id":"record_new"}}`))
		case http.MethodGet:
			q := r.URL.Query()
			if q.Get("type") != "TXT" || q.Get("comment.exact") != challengeComment {
				t.Errorf("list query %q", r.URL.RawQuery)
			}
			fmt.Fprintf(w, `{"success":true,"result_info":{"total_pages":1},"result":[
				{"id":"record_old","type":"TXT","comment":"paperboat-acme-challenge","name":"a.b.challenges.stg.example.test","created_on":%q},
				{"id":"record_spf","type":"TXT","name":"spf.challenges.stg.example.test","created_on":%q},
				{"id":"record_fresh","type":"TXT","comment":"paperboat-acme-challenge","name":"c.d.challenges.stg.example.test","created_on":%q},
				{"id":"record_outside","type":"TXT","comment":"paperboat-acme-challenge","name":"_acme-challenge.prod.example.test","created_on":%q}]}`, old, old, fresh, old)
		case http.MethodDelete:
			if failDelete {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			deleted = append(deleted, r.URL.Path)
			_, _ = w.Write([]byte(`{"success":true}`))
		}
	}))
	defer server.Close()
	provider, err := NewCloudflareDNSProvider(CloudflareDNSConfig{BaseURL: server.URL + "/client/v4/", ZoneID: "zone_123", TokenReference: "secret/cloudflare", TokenSource: testSecretSource{value: []byte("token")}, WriteBase: "stg.example.test", MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	zones, err := NewDNS01Zones(map[string]DNS01Provider{"challenges.stg.example.test": provider, "tunnels.stg.example.test": provider})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Present(context.Background(), DNS01Record{Domain: "x.example.com", Name: "x.example.com.abc.challenges.stg.example.test", AuthorizationName: "_acme-challenge.x.example.com", Value: "v", TTL: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if err := zones.SweepStale(context.Background(), time.Hour); err == nil {
		t.Fatal("a failed delete was not reported")
	}
	failDelete = false
	if err := zones.SweepStale(context.Background(), time.Hour); err != nil {
		t.Fatal(err)
	}
	if want := []string{"/client/v4/zones/zone_123/dns_records/record_old"}; !slices.Equal(deleted, want) {
		t.Fatalf("deleted %v, want %v (one provider swept once)", deleted, want)
	}
}
