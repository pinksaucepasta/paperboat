package localapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/appidentity"
)

// Only the account the service runs for and the service itself learn who is connecting, and only by a full address.
func TestWhoisAnswersOnlyTheOwner(t *testing.T) {
	ada := appidentity.Visitor{UserID: "usr_1", Email: "ada@example.test", Name: "Ada"}
	server := &Server{config: ServerConfig{OwnerUID: 1000, OwnerSID: "S-1-5-21-1", Whois: func(_ context.Context, network string, address netip.AddrPort) (appidentity.Visitor, error) {
		switch {
		case network == "udp":
			return appidentity.Visitor{}, errors.New("the worker is down")
		case address.Port() == 52144:
			return ada, nil
		}
		return appidentity.Visitor{}, nil
	}}}
	owner, stranger := Peer{UID: 1000, SID: "S-1-5-21-1"}, Peer{UID: 1001, SID: "S-1-5-21-2"}
	for _, test := range []struct {
		name, method, query string
		peer                Peer
		status              int
		named               bool
	}{
		{"known", "GET", "network=tcp&address=127.0.0.1:52144", owner, http.StatusOK, true},
		{"unknown", "GET", "network=tcp&address=127.0.0.1:1", owner, http.StatusOK, false},
		{"another account", "GET", "network=tcp&address=127.0.0.1:52144", stranger, http.StatusForbidden, false},
		{"no port", "GET", "network=tcp&address=127.0.0.1", owner, http.StatusBadRequest, false},
		{"other network", "GET", "network=unix&address=127.0.0.1:52144", owner, http.StatusBadRequest, false},
		{"other method", "DELETE", "network=tcp&address=127.0.0.1:52144", owner, http.StatusMethodNotAllowed, false},
		{"worker down", "GET", "network=udp&address=127.0.0.1:52144", owner, http.StatusServiceUnavailable, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			server.whois(response, httptest.NewRequest(test.method, "/v1/whois?"+test.query, nil), "request_1", test.peer)
			if response.Code != test.status || strings.Contains(response.Body.String(), ada.Email) != test.named {
				t.Fatalf("status = %d, body = %s", response.Code, response.Body)
			}
		})
	}
}
