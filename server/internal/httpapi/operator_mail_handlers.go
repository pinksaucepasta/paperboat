package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
	"github.com/pinksaucepasta/paperboat/shared/smtpmail"
)

// registerOperatorMail is the mail server in the admin panel's Settings.
func registerOperatorMail(mux *http.ServeMux, opts Options) {
	s := opts.Mail
	admin := func(pattern string, run func(w http.ResponseWriter, r *http.Request, p principal) error) {
		mux.Handle(pattern, operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, _ := principalFromContext(r.Context())
			if err := run(w, r, p); err != nil {
				writeOperatorMailError(w, r, err)
			}
		})))
	}
	admin("GET /v1/admin/settings/mail", func(w http.ResponseWriter, r *http.Request, _ principal) error {
		out, err := s.Settings(r.Context())
		if err != nil {
			return err
		}
		return data(w, out)
	})
	admin("PUT /v1/admin/settings/mail", func(w http.ResponseWriter, r *http.Request, p principal) error {
		var in transactionalmail.ServerInput
		if !operatorSecretBody(w, r, 8192, &in) {
			return transactionalmail.InvalidServer("Check what you entered.")
		}
		out, err := s.SaveServer(r.Context(), p.User.ID, in)
		if err != nil {
			return err
		}
		return data(w, out)
	})
	admin("DELETE /v1/admin/settings/mail", func(w http.ResponseWriter, r *http.Request, p principal) error {
		if err := s.RemoveServer(r.Context(), p.User.ID); err != nil {
			return err
		}
		return done(w)
	})
	admin("POST /v1/admin/settings/mail/test", func(w http.ResponseWriter, r *http.Request, p principal) error {
		if err := s.Test(r.Context(), p.User.PrimaryEmail); err != nil {
			return err
		}
		return data(w, map[string]string{"sent_to": p.User.PrimaryEmail})
	})
}

func writeOperatorMailError(w http.ResponseWriter, r *http.Request, err error) {
	noStore(w)
	var invalid transactionalmail.InvalidServer
	var failed *smtpmail.Error
	switch {
	case errors.As(err, &invalid):
		writeError(w, r, http.StatusBadRequest, "invalid_request", string(invalid))
	case errors.Is(err, transactionalmail.ErrPasswordNeeded):
		writeError(w, r, http.StatusBadRequest, "mail_password_needed", "Enter the password. The saved one is only for the mail server it was entered for.")
	case errors.Is(err, transactionalmail.ErrPasswordLost):
		writeError(w, r, http.StatusBadRequest, "mail_password_needed", "The saved password can no longer be read. Enter it again.")
	case errors.Is(err, transactionalmail.ErrNoConsole):
		writeError(w, r, http.StatusConflict, "mail_unavailable", "This server does not know its console's https address, so mails could not link to it.")
	case errors.Is(err, transactionalmail.ErrOff):
		writeError(w, r, http.StatusConflict, "mail_off", "No mail server is set.")
	case errors.As(err, &failed):
		told := failed.Told()
		writeError(w, r, http.StatusConflict, "mail_test_failed", strings.ToUpper(told[:1])+told[1:])
	default:
		writeError(w, r, http.StatusServiceUnavailable, "mail_server_unavailable", "The mail server's settings could not be read or changed. Try again in a moment.", err)
	}
}
