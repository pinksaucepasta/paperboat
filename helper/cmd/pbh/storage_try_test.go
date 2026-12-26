package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

// The owner's storage is written, read and cleaned, with the bucket where the storage wants it, and a refusal says why.
func TestTryStorage(t *testing.T) {
	files, refuse := map[string]string{}, ""
	storage := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=boat-key/") || !strings.HasPrefix(r.URL.Path, "/boat/paperboat-check/") {
			t.Errorf("%s %s %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		if r.Method == refuse {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>Not with this key.</Message></Error>")
			return
		}
		switch r.Method {
		case http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			files[r.URL.Path] = string(body)
		case http.MethodGet:
			_, _ = io.WriteString(w, files[r.URL.Path])
		case http.MethodDelete:
			delete(files, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer storage.Close()
	server, err := containers.OwnStorage(func(name string) (string, error) {
		return map[string]string{"PAPERBOAT_STORAGE_ENDPOINT": storage.URL, "PAPERBOAT_STORAGE_REGION": "eu-1", "PAPERBOAT_STORAGE_BUCKET": "boat",
			"PAPERBOAT_STORAGE_ACCESS_KEY": "boat-key", "PAPERBOAT_STORAGE_SECRET_KEY": "12345678", "PAPERBOAT_STORAGE_PATH_STYLE": "true"}[name], nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for method, want := range map[string]string{"": "", http.MethodPut: "written: AccessDenied", http.MethodGet: "read back: AccessDenied", http.MethodDelete: "deleted: AccessDenied"} {
		refuse = method
		err := tryStorageWith(t.Context(), storage.Client().Transport, server)
		if (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("refusing %q: %v", method, err)
		}
		if method == http.MethodGet && len(files) != 0 {
			t.Error("the check left its file behind")
		}
		clear(files)
	}
}
