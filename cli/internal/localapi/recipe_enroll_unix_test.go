//go:build linux || darwin

package localapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recipeenv"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// POST /v1/local/recipe/enroll takes P8's JSON and answers {machine_id, identity_public_key, token_id,
// machine_public_key}; the client round-trips it.
func TestRecipeEnrollTakesTheContractJSON(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("run as a non-root user")
	}
	t.Setenv(usermode.Env, "1") // the same user stands in for paperboatd
	socket := filepath.Join(localAPITestDir(t), "enroll.sock")
	server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(),
		Source:       snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }),
		RecipeEnroll: enrollHook(t),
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
	var request RecipeEnrollRequest
	if err := decodeStrictJSON(strings.NewReader(enrollBody), &request); err != nil {
		t.Fatalf("the contract JSON does not decode: %v", err)
	}
	got, err := client.RecipeEnroll(ctx, request)
	if err != nil || got.MachineID != "mach_1" || got.TokenID != "abcdefgh23" || got.MachinePublicKey != enrollPublic {
		t.Fatalf("enroll = %+v, %v", got, err)
	}
	request.RecipeKey.Machine = request.RecipeKey.Machine[:31]
	if _, err := client.RecipeEnroll(ctx, request); err == nil {
		t.Fatal("a short machine key was accepted")
	}
}

// An enrollment the host child ended without keeping the recipe session reaches paperboatd as recipeenv.NotKeptError,
// the server's refusal marked as such, so recipe-bind revokes the session and pb pair shows the sentence as is. Any
// other failure stays a plain remote error.
func TestRecipeEnrollCarriesTheNotKeptAnswer(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("run as a non-root user")
	}
	t.Setenv(usermode.Env, "1") // the same user stands in for paperboatd
	refusal := "This machine is already registered in Paperboat; a recipe install only adds new machines.\nRun `pb uninstall`."
	var answer error
	socket := filepath.Join(localAPITestDir(t), "enroll.sock")
	server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(),
		Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }),
		RecipeEnroll: func(context.Context, RecipeEnrollRequest) (RecipeEnrollResult, error) {
			return RecipeEnrollResult{}, answer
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
	var request RecipeEnrollRequest
	if err := decodeStrictJSON(strings.NewReader(enrollBody), &request); err != nil {
		t.Fatal(err)
	}
	for _, sent := range []*recipeenv.NotKeptError{{Message: refusal, Refused: true}, {Message: "read the recipe key: is a directory"}} {
		answer = fmt.Errorf("enroll: %w", sent)
		_, err := client.RecipeEnroll(ctx, request)
		var got *recipeenv.NotKeptError
		if !errors.As(err, &got) || got.Refused != sent.Refused || got.Message != strings.Join(strings.Fields(sent.Message), " ") {
			t.Fatalf("sent %+v, got %v", sent, err)
		}
	}
	answer = errors.New("add this machine (pb setup): exit status 1")
	if _, err := client.RecipeEnroll(ctx, request); errors.As(err, new(*recipeenv.NotKeptError)) || err == nil {
		t.Fatalf("a plain failure = %v", err)
	}
}

// Whatever the work socket's outer gate admits (P1 lets root in), busy answers the login user and paperboatd, recipe
// enroll only paperboatd; recipe enroll refuses a body over its bound.
func TestBusyAndRecipeEnrollRefusePeersTheyDoNotServe(t *testing.T) {
	t.Setenv(usermode.Env, "0")
	server := &Server{config: ServerConfig{OwnerUID: 1000, RecipeEnroll: enrollHook(t)}}
	owner, other, root := Peer{UID: 1000}, Peer{UID: 1001}, Peer{UID: 0}
	busy := func(peer Peer) int {
		recorder := httptest.NewRecorder()
		server.busy(recorder, httptest.NewRequest(http.MethodGet, "/v1/local/busy", nil), localRequestID(), peer)
		return recorder.Code
	}
	enroll := func(peer Peer, body string) int {
		request := httptest.NewRequest(http.MethodPost, "/v1/local/recipe/enroll", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		server.recipeEnroll(recorder, request, localRequestID(), peer)
		return recorder.Code
	}
	if got := []int{busy(owner), busy(root), busy(other)}; got[0] != 200 || got[1] != 200 || got[2] != 403 {
		t.Fatalf("busy owner/root/other = %v, want 200/200/403", got)
	}
	if got := []int{enroll(root, enrollBody), enroll(owner, enrollBody), enroll(other, enrollBody)}; got[0] != 200 || got[1] != 403 || got[2] != 403 {
		t.Fatalf("enroll root/owner/other = %v, want 200/403/403", got)
	}
	if got := enroll(root, enrollBody[:len(enrollBody)-1]+`,"pad":"`+strings.Repeat("x", recipeEnrollMaxBytes)+`"}`); got != 400 {
		t.Fatalf("an oversized body = %d, want 400", got)
	}
}

// An enrollment outlasts the work socket's short timeouts (paperboatd's 5 s client, the server's request timeout):
// only ctx and the enroll limit bound it, while every other call keeps the client's short timeout.
func TestASlowRecipeEnrollOutlastsTheShortTimeouts(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("run as a non-root user")
	}
	t.Setenv(usermode.Env, "1") // the same user stands in for paperboatd
	const short = 200 * time.Millisecond
	socket := filepath.Join(localAPITestDir(t), "enroll.sock")
	answer := enrollHook(t)
	server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Timeout: short,
		Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }),
		RecipeEnroll: func(ctx context.Context, request RecipeEnrollRequest) (RecipeEnrollResult, error) {
			select {
			case <-ctx.Done():
				return RecipeEnrollResult{}, ctx.Err()
			case <-time.After(5 * short):
			}
			return answer(ctx, request)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = server.Run(ctx) }()
	waitForSocket(t, socket)
	client, err := NewClient(socket, short)
	if err != nil {
		t.Fatal(err)
	}
	var request RecipeEnrollRequest
	if err := decodeStrictJSON(strings.NewReader(enrollBody), &request); err != nil {
		t.Fatal(err)
	}
	if got, err := client.RecipeEnroll(ctx, request); err != nil || got.MachineID != "mach_1" {
		t.Fatalf("slow enroll = %+v, %v; want it to finish past the short timeouts", got, err)
	}
	silent := func(context.Context) (net.Conn, error) {
		local, remote := net.Pipe()
		go func() { _, _ = io.Copy(io.Discard, remote) }() // reads the request, never answers
		t.Cleanup(func() { _ = remote.Close() })
		return local, nil
	}
	started := time.Now()
	if _, err := newClientWithDial(socket, short, silent).Busy(ctx); err == nil || time.Since(started) > 10*short {
		t.Fatalf("busy from a silent host child: err=%v after %v, want a timeout after about %v", err, time.Since(started), short)
	}
}
