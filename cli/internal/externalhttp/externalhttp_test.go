package externalhttp

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
)

func TestTransportSendsPaperboatUserAgent(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.UserAgent() }))
	defer server.Close()
	request, err := http.NewRequest(http.MethodPut, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := (&http.Client{Transport: Transport()}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if want := "paperboat/" + buildinfo.Version; got != want {
		t.Fatalf("User-Agent=%q, want %q", got, want)
	}
	if Transport() != Transport() {
		t.Fatal("Transport is not shared")
	}
}
