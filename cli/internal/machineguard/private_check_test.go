//go:build linux || darwin || windows

package machineguard

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

// fakeResolver answers DNS over HTTPS from records ("A", "AAAA", "CNAME" of the random name, "owner" for the ownership record).
type fakeResolver struct {
	a, aaaa       []string
	alias, owner  bool
	rcode         dnsmessage.RCode
	status        int
	contentType   string
	otherQuestion bool
	names         []string
}

func (f *fakeResolver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var query dnsmessage.Message
	if err := query.Unpack(body); err != nil || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/dns-message" {
		http.Error(w, "bad query", http.StatusBadRequest)
		return
	}
	question := query.Questions[0]
	f.names = append(f.names, question.Name.String())
	reply := dnsmessage.Message{Header: dnsmessage.Header{Response: true, RCode: f.rcode}, Questions: query.Questions}
	add := func(kind dnsmessage.Type, body dnsmessage.ResourceBody) {
		reply.Answers = append(reply.Answers, dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: question.Name, Type: kind, Class: dnsmessage.ClassINET, TTL: 60}, Body: body})
	}
	target := dnsmessage.MustNewName("target.example.net.")
	switch question.Type {
	case dnsmessage.TypeA:
		if f.alias {
			add(dnsmessage.TypeCNAME, &dnsmessage.CNAMEResource{CNAME: target})
		}
		for _, value := range f.a {
			add(dnsmessage.TypeA, &dnsmessage.AResource{A: netip.MustParseAddr(value).As4()})
		}
	case dnsmessage.TypeAAAA:
		for _, value := range f.aaaa {
			add(dnsmessage.TypeAAAA, &dnsmessage.AAAAResource{AAAA: netip.MustParseAddr(value).As16()})
		}
	case dnsmessage.TypeCNAME:
		if f.owner {
			add(dnsmessage.TypeCNAME, &dnsmessage.CNAMEResource{CNAME: target})
		}
	}
	if f.otherQuestion {
		reply.Questions = []dnsmessage.Question{{Name: target, Type: question.Type, Class: question.Class}}
	}
	packed, err := reply.Pack()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", f.contentType)
	w.WriteHeader(f.status)
	_, _ = w.Write(packed)
}

func goodResolver() *fakeResolver {
	return &fakeResolver{a: []string{"127.100.0.1"}, owner: true, status: http.StatusOK, contentType: "application/dns-message"}
}

func TestPrivateDomainNeedsBothResolversAndTheServer(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(first, second *fakeResolver)
		server string
		status int
		want   bool
		failed bool // no answer, which proves nothing
	}{
		"all agree":                          {want: true},
		"another address":                    {change: func(_, f *fakeResolver) { f.a = []string{"192.0.2.7"} }},
		"a second address":                   {change: func(f, _ *fakeResolver) { f.a = append(f.a, "192.0.2.7") }},
		"an IPv6 address beside it":          {change: func(_, f *fakeResolver) { f.aaaa = []string{"2001:db8::1"} }},
		"through a CNAME":                    {change: func(f, _ *fakeResolver) { f.alias = true }},
		"no ownership record":                {change: func(_, f *fakeResolver) { f.owner = false }},
		"no such name":                       {change: func(f, _ *fakeResolver) { f.a, f.rcode = nil, dnsmessage.RCodeNameError }},
		"a failed lookup":                    {change: func(f, _ *fakeResolver) { f.rcode = dnsmessage.RCodeServerFailure }, failed: true},
		"HTTP error":                         {change: func(_, f *fakeResolver) { f.status = http.StatusForbidden }, failed: true},
		"a login page":                       {change: func(_, f *fakeResolver) { f.contentType = "text/html" }, failed: true},
		"an answer to another question":      {change: func(f, _ *fakeResolver) { f.otherQuestion = true }, failed: true},
		"the server does not know it":        {server: `{"data":{"private_domain":false,"points_to_computer":false}}`},
		"the server sees another address":    {server: `{"data":{"private_domain":true,"points_to_computer":false}}`},
		"the server does not answer":         {status: http.StatusServiceUnavailable, failed: true},
		"one says no while the other is out": {change: func(f, s *fakeResolver) { f.status, s.a = http.StatusForbidden, []string{"192.0.2.7"} }},
	} {
		t.Run(name, func(t *testing.T) {
			first, second := goodResolver(), goodResolver()
			if tc.change != nil {
				tc.change(first, second)
			}
			if tc.server == "" {
				tc.server = `{"data":{"private_domain":true,"points_to_computer":true}}`
			}
			if tc.status == 0 {
				tc.status = http.StatusOK
			}
			var path string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path = r.URL.Path
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.server)
			}))
			firstServer, secondServer := httptest.NewServer(first), httptest.NewServer(second)
			previous := publicResolvers
			publicResolvers = []string{firstServer.URL, secondServer.URL}
			got, err := checkPrivateDomain(t.Context(), server.URL, "home.example.com")
			publicResolvers = previous
			for _, s := range []*httptest.Server{server, firstServer, secondServer} { // Close waits for the requests still running
				s.Close()
			}
			if got != tc.want || (err != nil) != tc.failed {
				t.Fatalf("checkPrivateDomain = %v, %v; want %v, no answer %v", got, err, tc.want, tc.failed)
			}
			// Nobody outside learns a machine name: they are asked about one random name and the ownership record.
			for _, asked := range append(append(first.names, second.names...), strings.TrimPrefix(path, "/v1/private-names/")+".") {
				if label, rest, _ := strings.Cut(asked, "."); asked != "." && label != "_paperboat" && len(label) != 32 || asked != "." && rest != "home.example.com." {
					t.Fatalf("asked about %q", asked)
				}
			}
		})
	}
}

func TestOnlyGateway(t *testing.T) {
	for text, want := range map[string]bool{
		"127.100.0.1": true, "127.100.0.1 64:ff9b::7f64:1": true, "": false, "127.0.0.1": false, "127.100.0.1 192.0.2.7": false, "127.100.0.1 2001:db8::1": false, "::1": false,
	} {
		var addresses []netip.Addr
		for _, value := range strings.Fields(text) {
			addresses = append(addresses, netip.MustParseAddr(value))
		}
		if got := onlyGateway(addresses); got != want {
			t.Errorf("onlyGateway(%s) = %v", text, got)
		}
	}
}

// The request a daemon sends stays decodable by the guard's strict reader.
func TestPrivateDomainsRequestShape(t *testing.T) {
	data, err := json.Marshal(request{Operation: "private_domains", Domains: []string{"home.example.com"}})
	if err != nil || string(data) != `{"operation":"private_domains","domains":["home.example.com"]}` {
		t.Fatalf("%s, %v", data, err)
	}
}
