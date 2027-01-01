package edgehttp

import (
	"bytes"
	"crypto/tls"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// A panic of a page's handler keeps its stack in the log.
func TestBrandedPagePanicIsLogged(t *testing.T) {
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	certified := httptest.NewTLSServer(http.NotFoundHandler())
	defer certified.Close()
	client, server := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		serveBrandedPage(server, &tls.Config{Certificates: certified.TLS.Certificates}, func(http.ResponseWriter, *http.Request) { panic("page broke") })
	}()
	visitor := tls.Client(client, &tls.Config{InsecureSkipVerify: true})
	_, _ = io.WriteString(visitor, "GET / HTTP/1.1\r\nHost: page.example.test\r\n\r\n")
	_, _ = io.Copy(io.Discard, visitor) // until the server closed it
	_ = visitor.Close()
	<-done
	if !strings.Contains(out.String(), "page broke") || !strings.Contains(out.String(), "goroutine ") {
		t.Fatalf("logged %q", out.String())
	}
}
