package httpapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/publicationdns"
)

// A domain added while the region's only node is still being checked from outside is told so, and is no server error.
func TestADomainOnANodeThatIsNotReachedYet(t *testing.T) {
	rec := httptest.NewRecorder()
	writeTunnelResourceError(rec, httptest.NewRequest(http.MethodPost, "/v1/tunnels/tun_1/domains", nil), fmt.Errorf("add the domain: %w", publicationdns.ErrSelfhostPlacementRequired))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"region_not_available"`) || !strings.Contains(rec.Body.String(), "can be reached from the internet yet") {
		t.Fatalf("answer = %d %s", rec.Code, rec.Body)
	}
}
