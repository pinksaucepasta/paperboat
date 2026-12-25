package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/teaminbox"
)

// Both ways to ask for a send say that a team can connect storage for offline machines, and only when that would help.
func TestOfflineTeammateIsToldAboutTeamStorage(t *testing.T) {
	for name, write := range map[string]func(http.ResponseWriter, *http.Request, error){"prepare": writePrepareInboxError, "inbox": teamInboxError} {
		for _, err := range []error{teaminbox.ErrNoStorage, teaminbox.ErrOffline} {
			w := httptest.NewRecorder()
			write(w, httptest.NewRequest(http.MethodPost, "/", nil), err)
			said := strings.Contains(w.Body.String(), teamStorageHint)
			if want := err == teaminbox.ErrNoStorage; w.Code != http.StatusConflict || said != want {
				t.Errorf("%s, %v: status %d, storage named %v, want %v: %s", name, err, w.Code, said, want, w.Body)
			}
		}
	}
}
