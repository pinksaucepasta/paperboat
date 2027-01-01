package httpaccess

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"
)

func TestErrorLogDropsOnlyStrangerHandshakes(t *testing.T) {
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	errorLog := ErrorLog()
	errorLog.Printf("http: TLS handshake error from 192.0.2.1:1: EOF")
	errorLog.Printf("http: panic serving 192.0.2.1:1: boom")
	if got := out.String(); strings.Contains(got, "handshake") || !strings.Contains(got, "panic serving") {
		t.Fatalf("logged %q", got)
	}
}
