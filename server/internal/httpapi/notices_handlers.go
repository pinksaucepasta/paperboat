package httpapi

import (
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/announcements"
	"github.com/pinksaucepasta/paperboat/server/internal/customernotices"
)

// The operator's customer notices (price increase, terms change, new subprocessor, breach): preview with dry_run, then send.
// Sending is audited by the service; the operator guard has already required the target, a reason and an Idempotency-Key.
func registerOperatorNotices(mux *http.ServeMux, opts Options) {
	s := opts.CustomerNotices
	mux.Handle("GET /v1/admin/notices", operatorRoute(opts, operatorNoticeList(s)))
	mux.Handle("POST /v1/admin/notices", operatorRoute(opts, operatorNoticeSend(s)))
}

func operatorNoticeList(s *customernotices.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limit, ok := operatorPageLimit(w, r)
		if !ok {
			return
		}
		page, err := s.List(r.Context(), r.URL.Query().Get("cursor"), limit)
		if err != nil {
			writeNoticeError(w, r, err)
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: page})
	}
}

func operatorNoticeSend(s *customernotices.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in customernotices.Input
		r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		p, _ := principalFromContext(r.Context())
		out, err := s.Send(r.Context(), p.User.ID, r.Header.Get("Idempotency-Key"), in)
		if err != nil {
			writeNoticeError(w, r, err)
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: out})
	}
}

func writeNoticeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case expectedHTTPErrorOnly(err, customernotices.ErrInvalid, customernotices.ErrTooManyMail, announcements.ErrInvalid):
		writeError(w, r, 400, "invalid_request", announcementMessage(err, "Use the documented fields."))
	case expectedHTTPErrorOnly(err, customernotices.ErrConflict):
		writeError(w, r, 409, "operator_conflict", announcementMessage(err, "The notice conflicts with another."))
	case expectedHTTPErrorOnly(err, customernotices.ErrMailOff):
		writeError(w, r, 503, "mail_unavailable", "This server has no mail server set, so no notice can be sent. Announce it in the console instead.")
	default:
		writeError(w, r, 503, "notices_unavailable", "Notices are unavailable. Try again later.", err)
	}
}
