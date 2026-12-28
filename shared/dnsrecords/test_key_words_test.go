package dnsrecords

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/digitalocean/godo"
)

type answers func(*http.Request) (*http.Response, error)

func (a answers) RoundTrip(r *http.Request) (*http.Response, error) { return a(r) }
func (a answers) Do(r *http.Request) (*http.Response, error)        { return a(r) }

func answer(status int, contentType, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(body))}
}

// The real modules against made-up answers, shaped as each company's: a wrong key, a key without the domain, a key that may
// only read. The company's own text holds "s3cret", which must never come out.
func TestARefusedKeyIsToldWhatToChange(t *testing.T) {
	const (
		notAccepted = " did not accept this key. Copy it again, it may be cut off or expired."
		cannotSee   = "The key works but cannot see example.com. Give it access to this domain."
		onlyReads   = "The key can read example.com but not change it. Allow it to edit DNS records."
		unsure      = " refused the key or did not show example.com. Check that the key is whole and may access this domain."
	)
	cloudflareError := `{"success":false,"errors":[{"code":10000,"message":"s3cret"}],"result":null}`
	cloudflare := func(read, change int, zones string) answers {
		return func(r *http.Request) (*http.Response, error) {
			switch {
			case read != 200:
				return answer(read, "application/json", cloudflareError), nil
			case r.Method != http.MethodGet:
				return answer(change, "application/json", cloudflareError), nil
			case strings.HasSuffix(r.URL.Path, "/zones"):
				return answer(200, "application/json", `{"success":true,"result":[`+zones+`]}`), nil
			}
			return answer(200, "application/json", `{"success":true,"result":[],"result_info":{"page":1,"per_page":100,"total_count":0}}`), nil
		}
	}
	const oneZone = `{"id":"z","name":"example.com"}`
	hetzner := func(read, change int, code string) answers {
		refused := `{"error":{"code":"` + code + `","message":"s3cret"}}`
		return func(r *http.Request) (*http.Response, error) {
			switch {
			case read != 200:
				return answer(read, "application/json", refused), nil
			case r.Method != http.MethodGet:
				return answer(change, "application/json", refused), nil
			case strings.HasSuffix(r.URL.Path, "/zones/example.com") && code == "not_found":
				return answer(404, "application/json", refused), nil
			case strings.HasSuffix(r.URL.Path, "/zones/example.com"):
				return answer(200, "application/json", `{"zone":{"id":1,"name":"example.com","ttl":3600}}`), nil
			case strings.Contains(r.URL.Path, "/rrsets/"):
				return answer(404, "application/json", `{"error":{"code":"not_found","message":"s3cret"}}`), nil
			}
			return answer(200, "application/json", `{"rrsets":[]}`), nil
		}
	}
	for name, test := range map[string]struct {
		company string
		fake    answers
		want    string
	}{
		"cloudflare cut off":      {"cloudflare", cloudflare(400, 0, ""), "Cloudflare" + notAccepted},
		"cloudflare wrong":        {"cloudflare", cloudflare(403, 0, ""), "Cloudflare" + unsure},
		"cloudflare other domain": {"cloudflare", cloudflare(200, 0, ""), cannotSee},
		"cloudflare read only":    {"cloudflare", cloudflare(200, 403, oneZone), onlyReads},
		"cloudflare limited":      {"cloudflare", cloudflare(429, 0, ""), "Cloudflare could not read the records of example.com: too many requests; try again in a few minutes (HTTP status 429)"},
		"hetzner wrong":           {"hetzner", hetzner(401, 0, "unauthorized"), "Hetzner" + notAccepted},
		"hetzner read only":       {"hetzner", hetzner(200, 403, "token_readonly"), onlyReads},
		"hetzner other project":   {"hetzner", hetzner(200, 0, "not_found"), "Hetzner" + unsure},
	} {
		t.Run(name, func(t *testing.T) {
			shared := http.DefaultTransport // Hetzner's module takes no client
			http.DefaultTransport = test.fake
			t.Cleanup(func() { http.DefaultTransport = shared })
			refusedWith(t, test.company, map[string]string{"api_token": "1"}, &http.Client{Transport: test.fake}, test.want)
		})
	}

	// DigitalOcean's module keeps its own transport, so its errors are given to the test as the module returns them.
	refusal := func(status int) error {
		return &godo.ErrorResponse{Response: &http.Response{StatusCode: status}, Message: "s3cret"}
	}
	for name, test := range map[string]struct {
		zone fakeZone
		want string
	}{
		"digitalocean wrong":        {fakeZone{fail: refusal(401)}, "DigitalOcean" + notAccepted},
		"digitalocean other domain": {fakeZone{fail: refusal(404)}, cannotSee},
		"digitalocean read only":    {fakeZone{failAdd: refusal(403)}, onlyReads},
	} {
		a := account(t, &test.zone)
		a.company.Label = "DigitalOcean"
		if err := a.TestKey(t.Context(), "example.com", "boat.example.com"); err == nil || err.Error() != test.want {
			t.Errorf("%s: got  %v\nwant %s", name, err, test.want)
		}
	}

	const zones = `<ListHostedZonesByNameResponse><HostedZones><HostedZone><Id>/hostedzone/Z</Id><Name>example.com.</Name><CallerReference>r</CallerReference></HostedZone></HostedZones><IsTruncated>false</IsTruncated><MaxItems>1</MaxItems></ListHostedZonesByNameResponse>`
	for name, test := range map[string]struct {
		read, change int
		code, zones  string
		want         string
	}{
		"route53 wrong id":     {read: 403, code: "InvalidClientTokenId", want: "Amazon Route 53" + notAccepted},
		"route53 wrong secret": {read: 403, code: "SignatureDoesNotMatch", want: "Amazon Route 53" + notAccepted},
		"route53 no rights":    {read: 403, code: "AccessDenied", want: cannotSee},
		"route53 other domain": {read: 200, zones: `<ListHostedZonesByNameResponse><HostedZones/><IsTruncated>false</IsTruncated><MaxItems>1</MaxItems></ListHostedZonesByNameResponse>`, want: "Amazon Route 53" + unsure},
		"route53 read only":    {read: 200, zones: zones, change: 403, code: "AccessDenied", want: onlyReads},
	} {
		t.Run(name, func(t *testing.T) {
			refused := `<ErrorResponse><Error><Type>Sender</Type><Code>` + test.code + `</Code><Message>s3cret</Message></Error></ErrorResponse>`
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/xml")
				switch {
				case test.read != 200:
					w.WriteHeader(test.read)
					io.WriteString(w, refused)
				case r.Method != http.MethodGet:
					w.WriteHeader(test.change)
					io.WriteString(w, refused)
				case strings.HasSuffix(r.URL.Path, "/hostedzonesbyname"):
					io.WriteString(w, test.zones)
				default:
					io.WriteString(w, `<ListResourceRecordSetsResponse><ResourceRecordSets/><IsTruncated>false</IsTruncated><MaxItems>100</MaxItems></ListResourceRecordSetsResponse>`)
				}
			}))
			defer server.Close()
			none := filepath.Join(t.TempDir(), "none") // not the AWS configuration of this machine
			for variable, value := range map[string]string{"AWS_ENDPOINT_URL_ROUTE_53": server.URL, "AWS_CONFIG_FILE": none, "AWS_SHARED_CREDENTIALS_FILE": none, "AWS_PROFILE": ""} {
				t.Setenv(variable, value)
			}
			refusedWith(t, "route53", map[string]string{"access_key_id": "1", "secret_access_key": "2"}, nil, test.want)
		})
	}
}

func refusedWith(t *testing.T, company string, settings map[string]string, client *http.Client, want string) {
	t.Helper()
	a, err := Open(company, settings, client)
	if err != nil {
		t.Fatal(err)
	}
	err = a.TestKey(t.Context(), "example.com", "boat.example.com")
	if err == nil || err.Error() != want {
		t.Errorf("got  %v\nwant %s", err, want)
	}
}
