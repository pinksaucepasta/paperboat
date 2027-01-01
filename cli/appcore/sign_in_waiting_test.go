//go:build linux

package appcore

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

func TestSignInWaitSaysThatAnAdminHasToApprove(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":{"code":"approval_pending"}}`)
	}))
	t.Cleanup(server.Close)
	c := testCore(t)
	c.issuer, c.http = server.URL, server.Client()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.signIn = &pendingSignIn{authorization: api.DeviceAuthorization{DeviceCode: "code", Interval: 1}, expires: serverclock.Now().Add(time.Minute), ctx: ctx, cancel: cancel}
	_, err := c.signInWait(arguments{})
	var said *userError
	if !errors.As(err, &said) || said.code != api.WaitingForApprovalCode || said.Error() != "Waiting for approval. An admin of this server has to let you in." {
		t.Fatalf("%#v", err)
	}
	if _, sent := c.report("sign-in", err); sent {
		t.Fatal("reported as a failure of the app")
	}
}
