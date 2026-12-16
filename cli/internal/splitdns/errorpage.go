package splitdns

import (
	"net/http"

	"github.com/pinksaucepasta/paperboat/shared/errorpage"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// WriteError answers a browser-facing gateway failure with the same branded page the edge shows. The page's
// reference is the Support-Reference header the caller already set (minted here when it has not), so the header
// and the page name one failure. retry adds Try again, for failures a reload can clear.
func WriteError(w http.ResponseWriter, status int, title, message string, retry bool) {
	ref := w.Header().Get(supportref.Header)
	if !supportref.Valid(ref) {
		ref = supportref.New()
		w.Header().Set(supportref.Header, ref)
	}
	page := errorpage.Page{Status: status, Title: title, Message: message, Reference: ref}
	if retry {
		page.ActionText = "Try again" // an empty href reloads the address
	}
	errorpage.Write(w, page)
}
