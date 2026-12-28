package main

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"

	"github.com/google/uuid"

	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

var errReportNoSignIn = errors.New("this computer has no sign-in for the server")

// signReport signs an error report for the person's own server: with their saved sign-in there, else as this paired
// machine (the background service has no sign-in of its own). Nothing is renewed for a report, and a credential only
// ever goes to the server that gave it.
func signReport(ctx context.Context, server string, request *http.Request, body []byte) error {
	if !statedir.Privileged() { // opening the store writes to the login user's folder, which root must not own files in
		if token := savedReportToken(server); token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
			return nil
		}
	}
	registration, err := configuredRegistration()
	if err != nil || !errorreport.SameServer(registration.ServerURL, server) {
		return errors.Join(errReportNoSignIn, err)
	}
	root, err := runtimeStateRoot()
	if err != nil {
		return err
	}
	machine, err := enrollment.LoadRuntimeIdentity(root, serverclock.Now().UTC())
	if err != nil {
		return err
	}
	operation := uuid.NewString()
	proof, err := enrollment.ProofSource{StateRoot: root, Clock: serverclock.Now}.Proof(ctx, operation, request.Method, request.URL.Path, body)
	if err != nil {
		return err
	}
	request.Header.Set("Idempotency-Key", operation)
	request.Header.Set("X-Paperboat-Machine-Identity", machine.Credential)
	request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
	return nil
}

// savedReportToken is the saved sign-in's access token for server while it is still good, else "".
func savedReportToken(server string) string {
	cfg, err := config.Load(errorreport.ConfigPath())
	if err != nil {
		return ""
	}
	cfg.ServerURL = server // the sign-ins are kept by server
	source, err := sessionauth.NewSource(cfg)
	if err != nil {
		return ""
	}
	credential, err := source.StoredCredential()
	if err != nil {
		return ""
	}
	return credential.AccessToken
}
