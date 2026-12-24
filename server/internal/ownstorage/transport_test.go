package ownstorage

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClientConnectsToTheInternalAddressUnderThePublicName(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Host+r.URL.Path)
	}))
	defer server.Close()
	client := Client("https://files.example.test", strings.TrimPrefix(server.URL, "http://"), time.Second)
	for url, want := range map[string]string{
		"https://files.example.test/bucket/key": "files.example.test/bucket/key",
		"https://bucket.files.example.test/key": "bucket.files.example.test/key",
	} {
		response, err := client.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if string(body) != want {
			t.Fatalf("GET %s reached %q, want %q", url, body, want)
		}
	}
	// Any other name is not sent to the storage service.
	if response, err := client.Get("https://other.invalid/"); err == nil {
		response.Body.Close()
		t.Fatal("a request for another host was redirected to the internal address")
	}
}
