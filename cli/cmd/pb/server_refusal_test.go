package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

func serverRefusal(status int, code, message string) *api.APIError {
	return &api.APIError{Status: status, Code: code, Message: "The server rejected the request.", ServerMessage: message}
}

// A 4xx says what the server said, with its code, in the human message and in --json, for any status.
func TestServerRefusalIsShownInItsOwnWordsWithItsCode(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity} {
		err := serverRefusal(status, "tunnel_team_mode_conflict", "This temporary tunnel already belongs to another team")
		message := commandFailureMessage(err, classifyCommandFailure(err))
		if !strings.Contains(message, "This temporary tunnel already belongs to another team") || !strings.Contains(message, "tunnel_team_mode_conflict") {
			t.Errorf("%d: message = %q", status, message)
		}
		if encoded := classifyCLIJSONError(err); encoded.Code != "tunnel_team_mode_conflict" {
			t.Errorf("%d: json code = %q", status, encoded.Code)
		}
	}
}

// A missing domain on own nodes: the server's sentence, then the pb commands for it.
func TestMissingTunnelDomainSaysWhatIsMissingAndTheNextStep(t *testing.T) {
	const words = "TCP and UDP tunnels on your own nodes need a domain of your own. Add one on the Domains page first."
	err := serverRefusal(http.StatusConflict, "tunnel_domain_required", words)
	message := commandFailureMessage(err, classifyCommandFailure(err))
	if !strings.Contains(message, words) || !strings.Contains(message, "`pb domain add <domain>`, then `pb domain show <domain>`") {
		t.Errorf("message = %q", message)
	}
	if encoded := classifyCLIJSONError(err); encoded.Code != "tunnel_domain_required" {
		t.Errorf("json code = %q", encoded.Code)
	}
}

// A session refusal (401) and a server error (5xx) keep their own handling.
func TestServerRefusalKeepsSessionAndServerErrorsAsTheyWere(t *testing.T) {
	if encoded := classifyCLIJSONError(serverRefusal(http.StatusUnauthorized, "unauthenticated", "x")); encoded.Category != "authentication" {
		t.Errorf("401 json = %#v", encoded)
	}
	err := serverRefusal(http.StatusServiceUnavailable, "upstream_down", "database down")
	if message := commandFailureMessage(err, classifyCommandFailure(err)); strings.Contains(message, "database down") {
		t.Errorf("a 5xx must not echo the server's words: %q", message)
	}
}

// A code the CLI already words itself keeps its own message; the server's words are only for codes it has no text for.
func TestServerRefusalDoesNotReplaceTheCLIsOwnMessage(t *testing.T) {
	err := &api.APIError{Status: http.StatusConflict, Code: "team_subscription_active", Message: api.PublicMessage("team_subscription_active"), ServerMessage: "Cancel the team subscription."}
	if message := apiErrorFallback(err); !strings.Contains(message, "Billing") || strings.Contains(message, "(team_subscription_active)") {
		t.Errorf("message = %q", message)
	}
	if encoded := classifyCLIJSONError(err); encoded.Code != "team_subscription_active" {
		t.Errorf("json code = %q", encoded.Code)
	}
}

func TestServerRefusalNeverEchoesACodeThatIsNotAConstant(t *testing.T) {
	err := serverRefusal(http.StatusBadRequest, "Bad Code /home/x", "Nope")
	message := commandFailureMessage(err, classifyCommandFailure(err))
	if strings.Contains(message, "/home/x") || !strings.Contains(message, "Nope") {
		t.Errorf("message = %q", message)
	}
}

func TestBoundedServerMessage(t *testing.T) {
	if got := api.BoundedServerMessage("  a\x1b[31mb\nc  "); got != "a[31mbc" {
		t.Errorf("got %q", got)
	}
	if got := api.BoundedServerMessage(strings.Repeat("x", 1000)); len(got) != 256 {
		t.Errorf("len = %d", len(got))
	}
}
