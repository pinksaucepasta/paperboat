package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/clientcaps"
)

func TestClientCapsRefreshCachesServerValuesAndFallsBack(t *testing.T) {
	t.Cleanup(func() { clientcaps.Set(clientcaps.Default()) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != clientcaps.Path {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"data":{"list_max":20,"recipe_tags":1000000}}`))
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "policy-client-caps.json")
	if err := refreshClientCaps(context.Background(), server.URL, path); err != nil {
		t.Fatal(err)
	}
	caps, fresh := readClientCaps(path)
	if !fresh || caps.ListMax != 20 || caps.RecipeTags != clientcaps.Default().RecipeTags || caps.MachineTerminals != 256 {
		t.Fatalf("cached caps = %+v fresh=%v", caps, fresh)
	}
	clientcaps.Set(caps)
	if maxListLimit() != 20 || defaultListLimit() != 20 {
		t.Fatalf("paging did not read the server caps: %d %d", maxListLimit(), defaultListLimit())
	}

	old := httptest.NewServer(http.NotFoundHandler()) // a server before the endpoint existed
	defer old.Close()
	missing := filepath.Join(t.TempDir(), "c.json")
	if refreshClientCaps(context.Background(), old.URL, missing) == nil {
		t.Fatal("an older server must not produce a cache")
	}
	if caps, fresh := readClientCaps(missing); fresh || caps != clientcaps.Default() {
		t.Fatalf("fallback = %+v", caps)
	}
}
