package errorpage

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWriteKeepsStatusAndEscapes(t *testing.T) {
	w := httptest.NewRecorder()
	Write(w, Page{Status: http.StatusBadGateway, Title: "T <b>", Message: "m", ActionText: "Try again", Reference: "support_x", Refresh: 5})
	body := w.Body.String()
	if w.Code != http.StatusBadGateway || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") ||
		w.Header().Get(ReferenceHeader) != "support_x" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'none'; img-src data:;") {
		t.Fatalf("status %d headers %v", w.Code, w.Header())
	}
	for _, want := range []string{"support_x", "Try again", "Error 502", `content="5"`, "T &lt;b&gt;", `url("data:image/png;base64,iVBOR`, `<link rel="icon" href="data:image/svg+xml;base64,PHN2Zy`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}
