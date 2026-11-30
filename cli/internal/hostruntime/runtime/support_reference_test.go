package runtime

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

func TestAdoptSupportReference(t *testing.T) {
	valid := supportref.New()
	for _, c := range []struct{ header, want string }{
		{valid, valid},
		{"", ""},
		{"support_<script>", ""},
		{"Bearer abc", ""},
	} {
		var got string
		handler := adoptSupportReference(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = supportref.FromContext(r.Context()) }))
		request := httptest.NewRequest(http.MethodPost, "/v1/preview-launches", nil)
		if c.header != "" {
			request.Header.Set(supportref.Header, c.header)
		}
		handler.ServeHTTP(httptest.NewRecorder(), request)
		if got != c.want {
			t.Fatalf("header %q: context reference %q, want %q", c.header, got, c.want)
		}
	}
}
