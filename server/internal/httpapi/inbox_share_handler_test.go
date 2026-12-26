package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/browseraccess"
	"github.com/pinksaucepasta/paperboat/server/internal/inboxdispatch"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

// shareHTTP shares fileIDs, joined by commas.
func shareHTTP(t *testing.T, fileIDs, body, key string) *http.Request {
	t.Helper()
	request := inboxHTTP(http.MethodPost, "share", true, map[string]string{"Idempotency-Key": key})
	ids, _ := json.Marshal(strings.Split(fileIDs, ","))
	request.Body = httpBody(`{"file_ids":` + string(ids) + `,` + strings.TrimPrefix(body, "{"))
	return request
}

func httpBody(body string) *readCloser { return &readCloser{strings.NewReader(body)} }

type readCloser struct{ *strings.Reader }

func (readCloser) Close() error { return nil }

func shareBody(hours int) string {
	return `{"access_mode":"public","expires_at":"` + time.Now().Add(time.Duration(hours)*time.Hour).UTC().Format(time.RFC3339) + `"}`
}

func TestInboxShareCreatesAFileTunnelOnThatMachine(t *testing.T) {
	inbox := &fakeInboxAPI{size: 10}
	leases := &fakeTunnelLeaseAPI{create: tunnellease.CreateResult{
		Tunnel: tunnellease.Tunnel{ID: "tunnel_1"}, ETag: `"e"`,
		Operation: tunnelapi.Operation{ID: "operation_1", State: "succeeded"},
	}}
	handler := userMachineInboxShare(fakeInboxAuthority{}, inbox, leases, nil, 1<<20)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, shareHTTP(t, validInboxFile, shareBody(8), "key-1"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d body %s", recorder.Code, recorder.Body)
	}
	var answer struct {
		Data tunnellease.Tunnel `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || answer.Data.ID != "tunnel_1" || recorder.Header().Get("ETag") != `"e"` {
		t.Fatalf("answer %s (%v)", recorder.Body, err)
	}
	got := leases.createRequest
	if got.OwnerMachineID != "machine_1" || got.OwnerSessionKind != "foreground" || got.Target != (tunnellease.Target{Scheme: "file", Address: validInboxFile}) ||
		got.AccessMode != "public" || got.ExpiresAt == nil || got.IdempotencyKey != "key-1" || got.Domains == nil || !strings.HasPrefix(got.OwnerSessionID, "console_") {
		t.Fatalf("create request %+v", got)
	}
	if len(inbox.sized) != 1 || inbox.sized[0].FileID != validInboxFile || inbox.sized[0].MachineID != "machine_1" {
		t.Fatalf("size request %+v", inbox.sized)
	}
	// The same key replays the same create: the owner session does not change between retries.
	first := got.OwnerSessionID
	handler.ServeHTTP(httptest.NewRecorder(), shareHTTP(t, validInboxFile, shareBody(8), "key-1"))
	if leases.createRequest.OwnerSessionID != first {
		t.Fatal("owner session must be derived from the Idempotency-Key")
	}
	// pb is signed in with a session of its own, which is not the machine the lease belongs to.
	request := shareHTTP(t, validInboxFile, shareBody(8), "key-2")
	handler.ServeHTTP(httptest.NewRecorder(), request.WithContext(context.WithValue(request.Context(), authContextKey{}, principal{User: auth.User{ID: "user_1"}, Client: &auth.ClientPrincipal{SessionID: "cli_1", Scopes: []string{"tunnels:write"}}})))
	if got := leases.createActor; leases.createRequest.IdempotencyKey != "key-2" || got.AccountID != "user_1" || got.MachineID != "" {
		t.Fatalf("the lease is asked for by %+v", got)
	}

	// Several files and folders in one link: their ids in the order asked, each one's size asked for.
	both := validInboxFile + ",0000000000000001"
	inbox.sized = nil
	handler.ServeHTTP(httptest.NewRecorder(), shareHTTP(t, both, shareBody(8), "key-2"))
	if leases.createRequest.Target.Address != both || len(inbox.sized) != 2 {
		t.Fatalf("several: %+v, %d sizes", leases.createRequest.Target, len(inbox.sized))
	}
}

type fakeViewerPolicies struct {
	got browseraccess.SetViewerPolicyRequest
	err error
}

func (f *fakeViewerPolicies) SetViewerPolicy(_ context.Context, in browseraccess.SetViewerPolicyRequest) (browseraccess.ViewerPolicy, error) {
	f.got = in
	return browseraccess.ViewerPolicy{}, f.err
}

// The people of a link are saved with it, by a signed-in person only: an API token lets nobody in.
func TestInboxShareSavesThePeopleOfAPrivateLink(t *testing.T) {
	const people = `"allowed_emails":["Ana@Example.test","*@company.test"]`
	private := strings.Replace(shareBody(8), `"access_mode":"public"`, `"access_mode":"private",`+people, 1)
	person := principal{User: auth.User{ID: "user_1"}, Client: &auth.ClientPrincipal{SessionID: "app_1", Scopes: testAppScopes}}
	token := person
	token.APIToken = &apitokens.Principal{TokenID: "token_1"}
	for _, tc := range []struct {
		name, body string
		who        principal
		replayed   bool
		err        error
		status     int
		created    bool
	}{
		{"a person", private, person, false, nil, http.StatusOK, true},
		{"an API token", private, token, false, nil, http.StatusForbidden, false},
		{"a public link", strings.Replace(private, "private", "public", 1), person, false, nil, http.StatusBadRequest, false},
		{"not an address", strings.Replace(private, "Ana@Example.test", "ana", 1), person, false, nil, http.StatusBadRequest, false},
		{"asked again", private, person, true, browseraccess.ErrPolicyConflict, http.StatusOK, true},
		{"not saved", private, person, false, errors.New("down"), http.StatusServiceUnavailable, true},
	} {
		viewers := &fakeViewerPolicies{err: tc.err}
		leases := &fakeTunnelLeaseAPI{create: tunnellease.CreateResult{Tunnel: tunnellease.Tunnel{ID: "tunnel_1"}, Operation: tunnelapi.Operation{ID: "operation_1", State: "succeeded"}, Replayed: tc.replayed}}
		request := shareHTTP(t, validInboxFile, tc.body, "key-1")
		request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, tc.who))
		recorder := httptest.NewRecorder()
		userMachineInboxShare(fakeInboxAuthority{}, &fakeInboxAPI{size: 1}, leases, viewers, 1<<20).ServeHTTP(recorder, request)
		if created := leases.createRequest.Target.Scheme != ""; recorder.Code != tc.status || created != tc.created {
			t.Fatalf("%s: status %d, created %v: %s", tc.name, recorder.Code, created, recorder.Body)
		}
		if stopped := leases.mutation.IdempotencyKey != ""; stopped != (tc.status == http.StatusServiceUnavailable) {
			t.Fatalf("%s: stopped %v; only a link whose people were not saved is", tc.name, stopped)
		}
		if tc.created && leases.createRequest.RequestHash == ([sha256.Size]byte{}) {
			t.Fatalf("%s: the same key with another list would answer with this link", tc.name)
		}
		if got := viewers.got; tc.created && (got.ActorAccountID != "user_1" || got.ResourceID != "tunnel_1" || got.Audience != browseraccess.AudienceSpecificEmails || strings.Join(got.AllowedEmails, " ") != "ana@example.test *@company.test") {
			t.Fatalf("%s: saved %+v", tc.name, got)
		}
	}
}

func TestInboxShareRefusals(t *testing.T) {
	cases := []struct {
		name      string
		authority fakeInboxAuthority
		inbox     *fakeInboxAPI
		createErr error
		fileID    string
		body, key string
		status    int
		code      string
	}{
		{"stranger", fakeInboxAuthority{err: usermachines.ErrNotFound}, &fakeInboxAPI{size: 1}, nil, validInboxFile, shareBody(1), "k", http.StatusNotFound, "user_machine_not_found"},
		{"malformed id", fakeInboxAuthority{}, &fakeInboxAPI{size: 1}, nil, "../../etc/passwd", shareBody(1), "k", http.StatusBadRequest, "invalid_request"},
		{"no files", fakeInboxAuthority{}, &fakeInboxAPI{size: 1}, nil, "", shareBody(1), "k", http.StatusBadRequest, "invalid_request"},
		{"one file twice", fakeInboxAuthority{}, &fakeInboxAPI{size: 1}, nil, validInboxFile + "," + validInboxFile, shareBody(1), "k", http.StatusBadRequest, "invalid_request"},
		{"too large together", fakeInboxAuthority{}, &fakeInboxAPI{size: 600 << 10}, nil, validInboxFile + ",0000000000000001", shareBody(1), "k", http.StatusRequestEntityTooLarge, "file_too_large"},
		{"not in inbox", fakeInboxAuthority{}, &fakeInboxAPI{sizeErr: inboxdispatch.ErrFileNotFound}, nil, validInboxFile, shareBody(1), "k", http.StatusNotFound, "inbox_file_not_found"},
		{"too large", fakeInboxAuthority{}, &fakeInboxAPI{size: 2 << 20}, nil, validInboxFile, shareBody(1), "k", http.StatusRequestEntityTooLarge, "file_too_large"},
		{"offline", fakeInboxAuthority{}, &fakeInboxAPI{sizeErr: inboxdispatch.ErrMachineOffline}, nil, validInboxFile, shareBody(1), "k", http.StatusConflict, "machine_offline"},
		{"no key", fakeInboxAuthority{}, &fakeInboxAPI{size: 1}, nil, validInboxFile, shareBody(1), "", http.StatusBadRequest, "idempotency_required"},
		{"no expiry", fakeInboxAuthority{}, &fakeInboxAPI{size: 1}, nil, validInboxFile, `{"access_mode":"public"}`, "k", http.StatusBadRequest, "invalid_request"},
		{"plan limit", fakeInboxAuthority{}, &fakeInboxAPI{size: 1},
			&planlimits.LimitError{Kind: planlimits.Publications, Plan: planlimits.Free, Limit: 1, Used: 1}, validInboxFile, shareBody(1), "k", http.StatusConflict, ""},
		{"owner denied", fakeInboxAuthority{}, &fakeInboxAPI{size: 1},
			tunnellease.ErrOwnerDenied, validInboxFile, shareBody(1), "k", http.StatusForbidden, "forbidden"},
	}
	for _, tc := range cases {
		leases := &fakeTunnelLeaseAPI{err: tc.createErr}
		recorder := httptest.NewRecorder()
		userMachineInboxShare(tc.authority, tc.inbox, leases, nil, 1<<20).ServeHTTP(recorder, shareHTTP(t, tc.fileID, tc.body, tc.key))
		if recorder.Code != tc.status || tc.code != "" && !strings.Contains(recorder.Body.String(), `"`+tc.code+`"`) {
			t.Fatalf("%s: status %d body %s", tc.name, recorder.Code, recorder.Body)
		}
		if tc.createErr == nil && leases.createRequest.Target.Scheme != "" {
			t.Fatalf("%s: a refused share must not create a tunnel", tc.name)
		}
	}
}
