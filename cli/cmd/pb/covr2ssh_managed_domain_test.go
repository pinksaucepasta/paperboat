package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// managedSSHNames is the only validation of the server-supplied alias domain:
// the fetch layer passes LocalAccessBaseDomain through unchecked, so a bad
// domain must be refused here rather than handed to OpenSSH alias resolution.
func TestCovR2SSHManagedSSHDomain(t *testing.T) {
	for _, test := range []struct {
		name    string
		status  int
		domain  string
		endings []string
	}{
		{name: "valid domain is returned", status: http.StatusOK, domain: "machines.example.test"},
		{name: "empty domain is refused", status: http.StatusOK, domain: ""},
		{name: "uppercase domain is refused", status: http.StatusOK, domain: "EXAMPLE.test"},
		{name: "domain without a dot is refused", status: http.StatusOK, domain: "nodot"},
		{name: "leading hyphen label is refused", status: http.StatusOK, domain: "-bad.example.test"},
		{name: "trailing dot is refused", status: http.StatusOK, domain: "machines.example.test."},
		{name: "public suffix ending is refused", status: http.StatusOK, domain: "machines.example.test", endings: []string{"com"}},
		{name: "ending below another is refused", status: http.StatusOK, domain: "machines.example.test", endings: []string{"a.box.test"}},
		{name: "ending with OpenSSH syntax is refused", status: http.StatusOK, domain: "machines.example.test", endings: []string{"x\nHost *"}},
		{name: "server error is a discovery failure", status: http.StatusInternalServerError, domain: "machines.example.test"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodGet || r.URL.Path != "/v1/client-configuration" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if test.status != http.StatusOK {
					w.WriteHeader(test.status)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "covr2ssh_unavailable", "message": "unavailable"}})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": clientapi.ClientConfiguration{
					Version:               "1",
					LocalAccessBaseDomain: test.domain,
					SSHEndings:            append([]string{"box.test"}, append(test.endings, test.domain)...),
					MachinesURL:           "https://dashboard.example.test/dashboard/machines",
				}})
			}))
			defer server.Close()

			client := api.New(server.URL, config.Credential{AccessToken: "covr2ssh-token"}, server.Client())
			got, err := managedSSHNames(t.Context(), client)
			if calls.Load() != 1 {
				t.Fatalf("client-configuration calls = %d, want 1", calls.Load())
			}
			switch {
			case test.status != http.StatusOK:
				var refusal *api.APIError
				if got.Canonical() != "" || !errors.As(err, &refusal) || refusal.Status != test.status || !strings.Contains(err.Error(), "discover managed SSH domain") {
					t.Fatalf("got=%+v err=%v, want empty domain and a %d discovery failure", got, err, test.status)
				}
			case test.domain == "machines.example.test" && test.endings == nil:
				if err != nil || got.Canonical() != test.domain || got.Shown() != "box.test" {
					t.Fatalf("got=%+v err=%v, want the server domain %q", got, err, test.domain)
				}
			default:
				if got.Canonical() != "" || !errors.Is(err, sshnames.ErrInvalid) || !strings.Contains(err.Error(), "server returned an invalid managed SSH domain") {
					t.Fatalf("got=%+v err=%v, want empty domain and an invalid-domain refusal", got, err)
				}
			}
		})
	}
}
