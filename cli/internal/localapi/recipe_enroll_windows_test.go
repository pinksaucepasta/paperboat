//go:build windows

package localapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Recipe enrollment on Windows is paperboatd's (LocalSystem) alone: the login user, an elevated administrator and
// any other account are refused, and the body keeps its bound.
func TestRecipeEnrollIsForLocalSystemOnWindows(t *testing.T) {
	const ownerSID = "S-1-5-21-1111111111-2222222222-3333333333-1001"
	server := &Server{config: ServerConfig{OwnerSID: ownerSID, RecipeEnroll: enrollHook(t)}}
	enroll := func(peer Peer, body string) int {
		request := httptest.NewRequest(http.MethodPost, "/v1/local/recipe/enroll", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		server.recipeEnroll(recorder, request, localRequestID(), peer)
		return recorder.Code
	}
	system := Peer{SID: systemSID}
	owner := Peer{SID: ownerSID}
	admin := Peer{SID: "S-1-5-21-1111111111-2222222222-3333333333-500", Admin: true}
	other := Peer{SID: "S-1-5-21-1111111111-2222222222-3333333333-1002"}
	if got := []int{enroll(system, enrollBody), enroll(owner, enrollBody), enroll(admin, enrollBody), enroll(other, enrollBody)}; got[0] != 200 || got[1] != 403 || got[2] != 403 || got[3] != 403 {
		t.Fatalf("enroll system/owner/admin/other = %v, want 200/403/403/403", got)
	}
	if got := enroll(system, enrollBody[:len(enrollBody)-1]+`,"pad":"`+strings.Repeat("x", recipeEnrollMaxBytes)+`"}`); got != 400 {
		t.Fatalf("an oversized body = %d, want 400", got)
	}
}

// Over the real work pipe, the login user's own process (not LocalSystem) is refused before the enrollment runs.
func TestRecipeEnrollOverTheWorkPipeRefusesTheLoginUser(t *testing.T) {
	ownerSID := testCurrentSID(t)
	pipe := testPipePath(t)
	called := false
	server, err := NewServer(ServerConfig{
		SocketPath: pipe,
		OwnerSID:   ownerSID,
		Source:     windowsSnapshotSource(func(context.Context) (Snapshot, error) { return windowsValidSnapshot(1), nil }),
		RecipeEnroll: func(context.Context, RecipeEnrollRequest) (RecipeEnrollResult, error) {
			called = true
			return RecipeEnrollResult{}, errors.New("must not run")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	client, err := waitForWindowsClient(pipe, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var request RecipeEnrollRequest
	if err := json.Unmarshal([]byte(enrollBody), &request); err != nil {
		t.Fatal(err)
	}
	if _, err := client.RecipeEnroll(context.Background(), request); err == nil {
		t.Fatal("the login user's process enrolled the machine over the work pipe")
	}
	if called {
		t.Fatal("the enrollment ran for a caller that is not LocalSystem")
	}
	cancel()
	<-done
}
