package errorreport

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// A daemon control request names the reference its caller will report a failure under, so the server records the
// refusal under that one instead of minting its own; other hosts never see it.
func TestReferenceTransportNamesTheCallersReference(t *testing.T) {
	reference := supportref.New()
	var sent []string
	transport := ReferenceTransport(roundTripFunc(func(request *http.Request) (*http.Response, error) {
		sent = append(sent, request.URL.Host+" "+request.Header.Get(supportref.Header))
		return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
	}), "https://control.example.test")
	ctx := supportref.WithContext(context.Background(), reference)
	for _, target := range []string{"https://control.example.test/v1/machines", "https://objects.example.test/upload"} {
		request, _ := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		response, err := transport.RoundTrip(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
	}
	if len(sent) != 2 || sent[0] != "control.example.test "+reference || sent[1] != "objects.example.test " {
		t.Fatalf("sent %q, want the reference on the control request only", sent)
	}
}
