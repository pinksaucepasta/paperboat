//go:build linux || darwin

package localapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// POST /v1/local/recipe/enroll (contract A7) is paperboatd's alone: the login user is refused, the service (here the
// same account in user mode) gets the host child's answer for the token and machine key it gave.
func TestRecipeEnrollIsForTheServiceOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("run as a non-root user")
	}
	socket := filepath.Join(localAPITestDir(t), "enroll.sock")
	key := bytes.Repeat([]byte{7}, 32)
	server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(),
		Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }),
		RecipeEnroll: func(_ context.Context, request RecipeEnrollRequest) (RecipeEnrollResult, error) {
			if request.Token != "pbr_abc_def" || !bytes.Equal(request.MachineKey, key) {
				t.Errorf("request %+v", request)
			}
			return RecipeEnrollResult{MachineID: "mach_1", IdentityPublicKey: "pk", TokenID: "abc", MachinePublicKey: key}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = server.Run(ctx) }()
	waitForSocket(t, socket)
	client, err := NewClient(socket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(usermode.Env, "0")
	if _, err := client.RecipeEnroll(ctx, "pbr_abc_def", key); !errors.Is(err, ErrPermission) {
		t.Fatalf("login user enroll = %v, want ErrPermission", err)
	}
	t.Setenv(usermode.Env, "1")
	if _, err := client.RecipeEnroll(ctx, "pbr_abc_def", key[:31]); err == nil {
		t.Fatal("a short machine key was accepted")
	}
	got, err := client.RecipeEnroll(ctx, "pbr_abc_def", key)
	if err != nil || got.MachineID != "mach_1" || got.TokenID != "abc" || !bytes.Equal(got.MachinePublicKey, key) {
		t.Fatalf("enroll = %+v, %v", got, err)
	}
}

// Whatever the work socket's outer gate admits (P1 lets root in), busy answers only the login user and paperboatd,
// and recipe enroll only paperboatd.
func TestBusyAndRecipeEnrollRefusePeersTheyDoNotServe(t *testing.T) {
	t.Setenv(usermode.Env, "0")
	key := bytes.Repeat([]byte{7}, 32)
	server := &Server{config: ServerConfig{OwnerUID: 1000,
		RecipeEnroll: func(context.Context, RecipeEnrollRequest) (RecipeEnrollResult, error) {
			return RecipeEnrollResult{MachineID: "mach_1", IdentityPublicKey: "pk", TokenID: "abc", MachinePublicKey: key}, nil
		},
	}}
	owner, other, root := Peer{UID: 1000}, Peer{UID: 1001}, Peer{UID: 0}
	busy := func(peer Peer) int {
		recorder := httptest.NewRecorder()
		server.busy(recorder, httptest.NewRequest(http.MethodGet, "/v1/local/busy", nil), localRequestID(), peer)
		return recorder.Code
	}
	enroll := func(peer Peer) int {
		body, _ := json.Marshal(RecipeEnrollRequest{Token: "pbr_abc_def", MachineKey: key})
		request := httptest.NewRequest(http.MethodPost, "/v1/local/recipe/enroll", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		server.recipeEnroll(recorder, request, localRequestID(), peer)
		return recorder.Code
	}
	if got := []int{busy(owner), busy(root), busy(other)}; got[0] != 200 || got[1] != 200 || got[2] != 403 {
		t.Fatalf("busy owner/root/other = %v, want 200/200/403", got)
	}
	if got := []int{enroll(root), enroll(owner), enroll(other)}; got[0] != 200 || got[1] != 403 || got[2] != 403 {
		t.Fatalf("enroll root/owner/other = %v, want 200/403/403", got)
	}
}
