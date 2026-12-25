package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/environment"
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
)

func TestLargeUploadsTakeOnlyTheAccountsOwnTurns(t *testing.T) {
	admit := func(ctx context.Context, account string, size int64) (func(), bool) {
		r := httptest.NewRequest(http.MethodPut, "/v1/environment/scopes/personal/a/records", nil).WithContext(ctx)
		r.ContentLength = size
		return admitVaultUpload(httptest.NewRecorder(), r, account)
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	var held []func()
	for range vaultUploadsPerAccount {
		release, ok := admit(context.Background(), "upload_a", -1) // no stated size counts as large
		if !ok {
			t.Fatal("an account's own turn was refused")
		}
		held = append(held, release)
	}
	if _, ok := admit(ended, "upload_a", vaultSmallBody+1); ok {
		t.Error("an account got more large uploads than its turns")
	}
	for account, size := range map[string]int64{"upload_a": vaultSmallBody, "upload_b": vaultSmallBody + 1} {
		release, ok := admit(context.Background(), account, size)
		if !ok {
			t.Fatalf("%s with %d bytes waited for another upload", account, size)
		}
		release()
	}
	held[0]()
	release, ok := admit(context.Background(), "upload_a", -1)
	if !ok {
		t.Fatal("a finished upload did not give its turn back")
	}
	release()
	held[1]()
	vaultUploadsMu.Lock()
	defer vaultUploadsMu.Unlock()
	if vaultUploads["upload_a"] != nil || vaultUploads["upload_b"] != nil {
		t.Error("finished uploads are still kept")
	}
}

type rotateTeamFake struct {
	environmentVaultScopesAPI
	err     error
	rotated bool
}

func (f *rotateTeamFake) GetVaultTeam(context.Context, string, string) (environment.VaultTeamState, error) {
	return environment.VaultTeamState{Members: make([]environment.VaultTeamMember, 1)}, f.err
}

func (f *rotateTeamFake) RotateVaultTeam(context.Context, string, string, environment.VaultTeamRotate) (environment.VaultTeamState, error) {
	f.rotated = true
	return environment.VaultTeamState{}, nil
}

type countedReader struct {
	io.Reader
	read int
}

func (c *countedReader) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	c.read += n
	return n, err
}

// Someone outside the team sends nothing, and a small team's rotation is no larger than its members need.
func TestTeamRotationBodyFollowsTheTeam(t *testing.T) {
	bound := vaultprotocol.TeamRotateBytes(1)
	for name, test := range map[string]struct {
		err     error
		size    int
		status  int
		rotated bool
		unread  bool
	}{
		"outsider":  {err: environment.ErrKeyAuthorizationRequired, size: 100, status: http.StatusForbidden, unread: true},
		"fits":      {size: bound, status: http.StatusOK, rotated: true},
		"too large": {size: bound + 1, status: http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &rotateTeamFake{err: test.err}
			body := &countedReader{Reader: strings.NewReader("{" + strings.Repeat(" ", test.size-2) + "}")}
			r := httptest.NewRequest(http.MethodPost, "/v1/environment/teams/audit-team/rotate?workspace=audit-team", body)
			r.SetPathValue("team_id", "audit-team")
			r = r.WithContext(context.WithValue(r.Context(), authContextKey{}, principal{User: auth.User{ID: "upload_a"}}))
			w := httptest.NewRecorder()
			environmentVaultTeamHandler(fake, "rotate")(w, r)
			if w.Code != test.status || fake.rotated != test.rotated || (body.read == 0) != test.unread {
				t.Fatalf("status %d, rotated %v, read %d bytes: %s", w.Code, fake.rotated, body.read, w.Body)
			}
		})
	}
}
