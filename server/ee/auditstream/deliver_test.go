package auditstream

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/publicdial"
)

func TestSignatureIsHMACOfTimestampAndBody(t *testing.T) {
	at := time.Unix(1761200000, 0)
	got := signature("pbsig_secret", at, []byte("{\"id\":1}\n"))
	m := hmac.New(sha256.New, []byte("pbsig_secret"))
	m.Write([]byte("1761200000.{\"id\":1}\n"))
	if want := "t=1761200000,v1=" + hex.EncodeToString(m.Sum(nil)); got != want {
		t.Fatalf("signature = %s, want %s", got, want)
	}
	// The Paperboat tunnel edge strips Paperboat-* request headers as credentials; a receiver
	// behind it lost the signature (live F19-10 check, 2026-10-23).
	if strings.HasPrefix(strings.ToLower(SignatureHeader), "paperboat-") || strings.HasPrefix(strings.ToLower(SignatureHeader), "x-paperboat-") {
		t.Fatalf("%s is in the namespace proxies strip", SignatureHeader)
	}
}

func TestDestinationsOnlyOnThePublicInternet(t *testing.T) {
	for ip, public := range map[string]bool{"8.8.8.8": true, "2606:4700::1111": true, "10.0.0.1": false, "127.0.0.1": false, "169.254.169.254": false,
		"100.64.12.10": false, "192.168.1.1": false, "::1": false, "fd7a:115c:a1e0::1": false,
		// Forms that end at a private IPv4 address: IPv4-mapped, IPv4-compatible, NAT64 (well-known and local) and 6to4.
		"::ffff:10.0.0.1": false, "::10.0.0.1": false, "64:ff9b::10.0.0.1": false, "64:ff9b::169.254.169.254": false,
		"64:ff9b:1::a00:1": false, "2002:a00:1::1": false, "fec0::1": false, "0.0.0.0": false, "64:ff9b::8.8.8.8": true} {
		if publicdial.PublicIP(net.ParseIP(ip)) != public {
			t.Errorf("%s public=%v", ip, !public)
		}
	}
	for raw, ok := range map[string]bool{"https://http-inputs.example.test/services/collector/raw": true, "http://siem.example.test": false,
		"https://10.0.0.5/x": false, "https://localhost/x": false, "https://user:pw@siem.example.test": false, "https://metadata.internal/x": false} {
		if validURL(raw) != ok {
			t.Errorf("%s accepted=%v", raw, !ok)
		}
	}
}

func TestInputValidation(t *testing.T) {
	good := Input{URL: "https://s3.example.test", Region: "eu-central-1", Bucket: "audit-logs", Prefix: "paperboat/", AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "secret"}
	if !good.validate("s3", true) {
		t.Fatal("valid s3 refused")
	}
	if (Input{URL: "https://siem.example.test/hook", HeaderName: "Authorization", HeaderValue: "Splunk x"}).validate("https", true) != true {
		t.Fatal("valid https refused")
	}
	for name, in := range map[string]Input{
		"reserved header": {URL: "https://siem.example.test", HeaderName: "Pb-Signature", HeaderValue: "x"},
		"header no value": {URL: "https://siem.example.test", HeaderName: "Authorization"},
		"bad bucket":      {URL: good.URL, Region: good.Region, Bucket: "Bad_Bucket", AccessKeyID: "AKIA", SecretAccessKey: "s"},
		"no secret":       {URL: good.URL, Region: good.Region, Bucket: good.Bucket, AccessKeyID: "AKIA"},
	} {
		kind := "https"
		if in.Bucket != "" || in.AccessKeyID != "" {
			kind = "s3"
		}
		if in.validate(kind, true) {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestObjectKeysAreStableAndEncodedLikeTheSignature(t *testing.T) {
	at := time.Date(2026, 10, 23, 9, 0, 0, 0, time.UTC)
	if k := objectKey("/logs/", "team:acme", logAudit, at, 10, 42); k != "logs/team-acme/2026/10/23/10-42.ndjson.gz" {
		t.Fatalf("key = %s", k)
	}
	if k := objectKey("", "team:acme", logFlow, at, 7, 9); k != "team-acme/flows/2026/10/23/7-9.ndjson.gz" {
		t.Fatalf("flow key = %s", k)
	}
	u, err := objectURL("https://s3.example.test/", "audit", "a b/c.ndjson.gz")
	if err != nil || !strings.HasSuffix(u.String(), "/audit/a%20b/c.ndjson.gz") {
		t.Fatalf("url = %v err=%v", u, err)
	}
}

func TestAuditLinesNameTheirLogAndBatchesStopAtTheByteLimit(t *testing.T) {
	if got := string(auditLine([]byte(`{"id":"1","action":"team.x"}`))); got != `{"log":"audit","id":"1","action":"team.x"}` {
		t.Fatalf("audit line = %s", got)
	}
	s := &Service{cfg: config.Business{AuditStreamBatchBytes: 10}}
	body, first, last := s.batch([]batchLine{{[]byte("aaaa"), 3}, {[]byte("bbbb"), 5}, {[]byte("cccc"), 8}})
	if string(body) != "aaaa\nbbbb\n" || first != 3 || last != 5 {
		t.Fatalf("batch = %q %d-%d", body, first, last)
	}
	// One line larger than the limit still goes out alone, so a cursor never sticks.
	if body, first, last = s.batch([]batchLine{{[]byte("0123456789abc"), 4}}); string(body) != "0123456789abc\n" || first != 4 || last != 4 {
		t.Fatalf("oversized batch = %q %d-%d", body, first, last)
	}
	if body, _, _ = s.batch(nil); body != nil {
		t.Fatal("empty batch has a body")
	}
}
