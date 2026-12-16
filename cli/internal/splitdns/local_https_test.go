package splitdns

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocalMachineIndexDoesNotForward(t *testing.T) {
	var dials atomic.Int32 // the index's own reachability check (reach.go) is the one dial, shared by every load
	proxy, err := NewProxy(ProxyConfig{Domain: testBrowserDomain, Routes: map[string]BrowserRoute{
		"3000.laptop.local.example.test": {Address: netip.MustParseAddr("127.100.1.4"), Port: 3000, MachineID: "laptop"},
		"5173.laptop.local.example.test": {Address: netip.MustParseAddr("127.100.1.4"), Port: 5173, MachineID: "laptop"},
	}, DialContext: func(context.Context, string, string) (net.Conn, error) {
		dials.Add(1)
		return nil, errors.New("machine not reachable")
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		host, path, method string
		status             int
	}{
		{"laptop.local.example.test", "/", "GET", 200},
		{"laptop.local.example.test", "/", "HEAD", 200},
		{"laptop.local.example.test", "/", "POST", 405},
		{"laptop.local.example.test", "/secret", "GET", 404},
		{"absent.local.example.test", "/", "GET", 421},
	} {
		request := httptest.NewRequest(test.method, "https://"+test.host+test.path, nil)
		request.TLS = &tls.ConnectionState{ServerName: test.host}
		recorder := httptest.NewRecorder()
		proxy.ServeHTTP(recorder, request)
		if recorder.Code != test.status {
			t.Fatalf("%+v: %d", test, recorder.Code)
		}
		if test.status == 200 && test.method == "GET" && (!strings.Contains(recorder.Body.String(), "https://3000.laptop.local.example.test/") || !strings.Contains(recorder.Body.String(), "https://5173.laptop.local.example.test/")) {
			t.Fatal("index omitted current services")
		}
		if test.method == "HEAD" && recorder.Body.Len() != 0 {
			t.Fatal("HEAD included content")
		}
	}
	if got := dials.Load(); got != 1 {
		t.Fatalf("the index's loads made %d dials; want its one shared reachability check and no forwarding", got)
	}
	request := httptest.NewRequest("GET", "https://laptop.local.example.test/", nil)
	request.TLS = &tls.ConnectionState{ServerName: "3000.laptop.local.example.test"}
	recorder := httptest.NewRecorder()
	proxy.ServeHTTP(recorder, request)
	if recorder.Code != 421 || dials.Load() != 1 {
		t.Fatal("mismatched authority accepted")
	}
}

func TestLocalCRLIsValidatedMetadataOnly(t *testing.T) {
	ca, err := LoadOrCreateConstrainedCA(t.TempDir(), testBrowserDomain)
	if err != nil {
		t.Fatal(err)
	}
	crl, err := ca.RevocationList(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	proxy, err := NewProxy(ProxyConfig{Domain: testBrowserDomain, DialContext: func(context.Context, string, string) (net.Conn, error) { t.Fatal("CRL forwarded"); return nil, nil }, RevocationList: func(context.Context, string) ([]byte, []byte, error) { calls++; return ca.caCert.Raw, crl, nil }})
	if err != nil {
		t.Fatal(err)
	}
	path := CRLPath(ca.caCert.Raw)
	for _, test := range []struct {
		method, url string
		status      int
	}{
		{"GET", "http://127.100.0.1" + path, 200},
		{"HEAD", "http://127.100.0.1" + path, 200},
		{"POST", "http://127.100.0.1" + path, 405},
		{"GET", "http://127.100.0.1" + path + "?other=1", 404},
		{"GET", "http://unknown.local.example.test" + path, 404},
		{"GET", "https://127.100.0.1" + path, 404},
	} {
		request := httptest.NewRequest(test.method, test.url, nil)
		recorder := httptest.NewRecorder()
		proxy.ServeHTTP(recorder, request)
		if recorder.Code != test.status {
			t.Fatalf("%+v: %d", test, recorder.Code)
		}
		if test.method == "HEAD" && recorder.Body.Len() != 0 {
			t.Fatal("CRL HEAD included content")
		}
	}
	if calls != 2 {
		t.Fatalf("unexpected metadata calls %d", calls)
	}
	crl[len(crl)-1] ^= 1
	recorder := httptest.NewRecorder()
	proxy.ServeHTTP(recorder, httptest.NewRequest("GET", "http://127.100.0.1"+path, nil))
	if recorder.Code != 503 {
		t.Fatal("invalid signature served")
	}
}
