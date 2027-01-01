package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/spf13/cobra"
)

// A name under no verified domain is refused with its domain and the next step, and nothing is created.
func TestTunnelCreateChecksItsDomainFirst(t *testing.T) {
	item := func(hostname, state string) string {
		return `{"id":"wsd_12345678","hostname":"` + hostname + `","purpose":"tunnels","state":"` + state + `"}`
	}
	for name, test := range map[string]struct {
		domain, want string
		status       int
	}{
		"waiting":     {item("example.test", "pending_dns"), "pb domain verify example.test", 200},
		"elsewhere":   {item("badexample.test", "verified"), "pb domain add", 200},
		"verified":    {item("example.test", "verified"), "", 200},
		"private":     {strings.Replace(item("example.test", "verified"), "tunnels", "private", 1), "pb domain add", 200},
		"too deep":    {item("test", "verified"), "pb domain add", 200},
		"cannot list": {"", "", 403},
	} {
		t.Run(name, func(t *testing.T) {
			created := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/domains" {
					w.WriteHeader(test.status)
					_, _ = io.WriteString(w, `{"data":{"items":[`+test.domain+`],"pagination":{"limit":200,"offset":0,"total":1,"next_offset":null}}}`)
					return
				}
				created = true
				w.WriteHeader(http.StatusTeapot)
			}))
			defer server.Close()
			deps := tunnelCommandFixture(t, nil)
			deps.client = func(*cobra.Command) (*api.Client, error) {
				return api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client()), nil
			}
			command := tunnelCobraCommandV1()
			command.SetOut(io.Discard)
			command.SetErr(io.Discard)
			command.SetArgs([]string{"create", "demo", "--port", "8080", "--domain", "app.example.test"})
			err := command.ExecuteContext(deps.context(t.Context()))
			if created != (test.want == "") {
				t.Fatalf("sent a create: %t", created)
			}
			if message := userFacingError(err); !strings.Contains(message, test.want) || test.want != "" && !strings.Contains(message, "app.example.test") {
				t.Fatalf("message = %q", message)
			}
		})
	}
}

// When the server refuses a later step, its reason is shown with the recovery.
func TestTunnelCreateNamesWhyALaterStepFailed(t *testing.T) {
	refused := &api.APIError{Status: http.StatusConflict, Code: "domain_not_verified", ServerMessage: "The domain of app.example.test is not verified."}
	message := userFacingError(tunnelCreateDomainError("tunnel_12345678", "app.example.test", "route_12345678", "addition", refused))
	if !strings.Contains(message, "app.example.test is not verified") || !strings.Contains(message, "was created") {
		t.Fatalf("message = %q", message)
	}
}
