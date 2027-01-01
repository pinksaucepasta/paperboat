// Package filestoragetest is a file storage setting with S3 places in memory, for tests.
package filestoragetest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/filestorage"
	"github.com/pinksaucepasta/paperboat/server/internal/ownstorage"
	shared "github.com/pinksaucepasta/paperboat/shared/teambucket"
)

// S3 answers for every host; an object is one of its host's, so two hosts are two places.
type S3 struct {
	mu      sync.Mutex
	objects map[string][]byte
	rules   map[string][]byte // a bucket's CORS rules
	refuse  string            // the method, or LIST, that answers 403
	client  *http.Client
}

func (s *S3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key, method := r.Host+r.URL.Path, r.Method
	if r.URL.Query().Get("list-type") != "" {
		method = "LIST"
	}
	switch body, ok := s.objects[key]; {
	case method == s.refuse:
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<Error><Code>AccessDenied</Code><Message>not allowed</Message></Error>`)
	case r.URL.Query().Has("cors") && method == http.MethodPut: // the bucket's rules are no object
		s.rules[key], _ = io.ReadAll(r.Body)
	case r.URL.Query().Has("cors"):
		rules, ok := s.rules[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			rules = []byte(`<Error><Code>NoSuchCORSConfiguration</Code><Message>missing</Message></Error>`)
		}
		_, _ = w.Write(rules)
	case method == "LIST":
		_, _ = io.WriteString(w, `<ListBucketResult>`)
		bucket := strings.TrimRight(key, "/") + "/"
		for name := range s.objects {
			if object, in := strings.CutPrefix(name, bucket); in && strings.HasPrefix(object, r.URL.Query().Get("prefix")) {
				_, _ = io.WriteString(w, `<Contents><Key>`+object+`</Key></Contents>`)
			}
		}
		_, _ = io.WriteString(w, `</ListBucketResult>`)
	case method == http.MethodPut:
		body, _ = io.ReadAll(r.Body)
		if sum := r.Header.Get("X-Amz-Checksum-Sha256"); sum != "" {
			if got := sha256.Sum256(body); base64.StdEncoding.EncodeToString(got[:]) != sum {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		s.objects[key] = body
	case r.Method == http.MethodDelete:
		delete(s.objects, key)
		w.WriteHeader(http.StatusNoContent)
	case !ok:
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `<Error><Code>NoSuchKey</Code><Message>missing</Message></Error>`)
	default:
		_, _ = w.Write(body)
	}
}

// New is a server without plans whose admin can set any https://<name>.example.test as its storage.
func New(t *testing.T, store *db.DB) (*filestorage.Service, *S3) {
	t.Helper()
	store.SetEncryptionKey("test-encryption-key")
	for _, others := range []string{ // what other tests left waiting is in no storage of this one
		`UPDATE paperboat.team_inbox_requests SET stored_deleted_at=now() WHERE stored_prefix IS NOT NULL AND stored_deleted_at IS NULL`,
		`DELETE FROM paperboat.storage_cleanup`,
	} {
		if _, err := store.SQL().ExecContext(t.Context(), others); err != nil {
			t.Fatal(err)
		}
	}
	s3 := &S3{objects: map[string][]byte{}, rules: map[string][]byte{}}
	server := httptest.NewTLSServer(s3)
	t.Cleanup(server.Close)
	transport := server.Client().Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.ServerName = "example.com" // the test certificate's name
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, network, server.Listener.Addr().String())
	}
	s3.client = &http.Client{Transport: transport, Timeout: 30 * time.Second}
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.installation_settings WHERE name=$1`, ownstorage.Setting)
	})
	return &filestorage.Service{Storage: &ownstorage.Storage{DB: store, Timeout: 30 * time.Second, Transport: transport},
		Origins: []string{"https://console.example.test"}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}, s3
}

// Place is what an admin enters for the storage called name.
func Place(name string) filestorage.Input {
	return filestorage.Input{Place: filestorage.S3, Endpoint: "https://" + name + ".example.test", Region: "test-region", Bucket: "files", PathStyle: true, AccessKey: "test-access", SecretKey: "test-" + name}
}

// Refuse has every request with method refused; "" ends that.
func (s *S3) Refuse(method string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuse = method
}

// Objects is how many objects there are, in every place.
func (s *S3) Objects() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.objects)
}

// Do uses a signed address as a machine or a browser does, and returns the answer.
func (s *S3) Do(t *testing.T, method string, to shared.Authority, body []byte) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, to.URL, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range to.Headers {
		request.Header.Set(name, value)
	}
	response, err := s.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(answer)
}
