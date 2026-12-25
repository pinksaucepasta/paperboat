//go:build darwin || linux || windows

package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	"github.com/pinksaucepasta/paperboat/shared/operationrevocation"
)

// Files held for a phone that was removed leave the machine at its next check, not when their retention ends.
func TestRevocationRefreshDeletesHeldFilesNobodyCanCollect(t *testing.T) {
	root := t.TempDir()
	durable, err := store.Open(t.Context(), store.Config{Root: filepath.Join(root, "state")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = durable.Close() })
	files := filepath.Join(root, "files")
	transfers, err := filetransfer.New(filetransfer.Config{Root: files, LocalMachineID: "machine_1", Store: durable})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("held"))
	// The last one is for a terminal's client on another machine: not an app's, so never asked about.
	for _, to := range [][3]string{{"app_1", "app_1", "delivery_1"}, {"app_2", "app_2", "delivery_2"}, {"machine_2", "cli_1", "ses_1"}} {
		created, err := transfers.Create(t.Context(), filetransfer.CreateRequest{
			BatchID: "fb_" + to[2], SourceMachineID: "machine_1", DestinationMachineID: to[0], DeliveryClientID: to[1], SessionID: to[2], InitiatingUserID: "user_1",
			Files: []filetransfer.File{{Basename: "a.txt", Size: 4, SHA256: hex.EncodeToString(sum[:])}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := transfers.Append(t.Context(), created[0].ID, 0, strings.NewReader("held")); err != nil {
			t.Fatal(err)
		}
		if _, err := transfers.Complete(t.Context(), created[0].ID); err != nil {
			t.Fatal(err)
		}
	}
	var asked []operationrevocation.HeldDelivery
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			HeldDeliveries []operationrevocation.HeldDelivery `json:"held_deliveries"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
		}
		asked = input.HeldDeliveries
		_, _ = w.Write([]byte(`{"jtis":[],"ended_deliveries":["delivery_1","ses_1"]}`))
	}))
	defer server.Close()
	service, err := newRevocationRefreshService(server.URL+"/v1/helper-trust/revocations", revocationTestAuth{}, revocationTestAuth{}, func() (string, error) {
		return "operation_revocation_refresh", nil
	}, auth.NewRevocationCache(), server.Client().Transport, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	service.held.Store(transfers)
	if err := service.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 2 || asked[0] != (operationrevocation.HeldDelivery{AppID: "app_1", DeliveryID: "delivery_1"}) || asked[1].DeliveryID != "delivery_2" {
		t.Fatalf("asked about %+v", asked)
	}
	for client, want := range map[[2]string]int{{"app_1", "delivery_1"}: 0, {"app_2", "delivery_2"}: 1, {"cli_1", "ses_1"}: 1} {
		if left, err := transfers.Pending(t.Context(), client[0], client[1], 10); err != nil || len(left) != want {
			t.Errorf("%v holds %d files, %v; want %d", client, len(left), err, want)
		}
	}
	if left, err := os.ReadDir(files); err != nil || len(left) != 2 {
		t.Errorf("the spool holds %v, %v; want the other two files", left, err)
	}
}

// A machine that keeps a send for an offline computer hands it over when the server says the computer is back, once,
// and again after a failure. It tells the server its pb sign-in only when that changed.
func TestRevocationRefreshHandsOverHeldSends(t *testing.T) {
	root := t.TempDir()
	durable, err := store.Open(t.Context(), store.Config{Root: filepath.Join(root, "state")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = durable.Close() })
	transfers, err := filetransfer.New(filetransfer.Config{Root: filepath.Join(root, "files"), LocalMachineID: "machine_1", Store: durable})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("held"))
	created, err := transfers.Create(t.Context(), filetransfer.CreateRequest{
		BatchID: "held:request_1", SourceMachineID: "machine_9", DestinationMachineID: "request_1", DeliveryClientID: "request_1", SessionID: "request_1", InitiatingUserID: "user_1",
		Files: []filetransfer.File{{Basename: "sealed", Size: 4, SHA256: hex.EncodeToString(sum[:])}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := transfers.Append(t.Context(), created[0].ID, 0, strings.NewReader("held")); err != nil {
		t.Fatal(err)
	}
	if _, err := transfers.Complete(t.Context(), created[0].ID); err != nil {
		t.Fatal(err)
	}
	var signIns []string
	ready := `[]`
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			SignedIn *string `json:"signed_in_session"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
		}
		if input.SignedIn != nil {
			signIns = append(signIns, *input.SignedIn)
		}
		_, _ = w.Write([]byte(`{"jtis":[],"ready_deliveries":` + ready + `,"sign_in_saved":` + map[bool]string{true: "true", false: "false"}[input.SignedIn != nil] + `}`))
	}))
	defer server.Close()
	service, err := newRevocationRefreshService(server.URL+"/v1/helper-trust/revocations", revocationTestAuth{}, revocationTestAuth{}, func() (string, error) {
		return "operation_revocation_refresh", nil
	}, auth.NewRevocationCache(), server.Client().Transport, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	service.held.Store(transfers)
	signedIn, unreadable := "session_1", error(nil)
	service.signIn = func() (string, error) { return signedIn, unreadable }
	var pushed []string
	refused := errors.New("the computer went away again")
	service.push = func(_ context.Context, id, path string) error {
		if data, err := os.ReadFile(path); err != nil || string(data) != "held" {
			t.Errorf("pushed %q, %v", data, err)
		}
		pushed = append(pushed, id)
		return refused
	}
	refresh := func(want int) {
		t.Helper()
		if err := service.refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		service.pushing.Wait()
		if len(pushed) != want {
			t.Fatalf("pushed %v, want %d", pushed, want)
		}
	}
	refresh(0)
	ready = `["request_1","request_unknown"]`
	refresh(1)
	refresh(1) // the retry waits, spread by half (backoff.Retry)
	if due, ok := service.pushDue(); !ok || due > revocationMaximumRetry/2*3 {
		t.Errorf("the next try is due in %v, %v: no event tells of it", due, ok)
	}
	service.pushes["request_1"].next = time.Time{}
	refused = nil
	refresh(2)
	refresh(2) // handed over: the server learns from the computer that it arrived
	if pushed[0] != "request_1" || pushed[1] != "request_1" {
		t.Errorf("pushed %v", pushed)
	}
	ready = `[]`
	refresh(2)
	if due, ok := service.pushDue(); ok {
		t.Errorf("nothing is left to hand over, yet a check is due in %v", due)
	}
	unreadable = errors.New("locked")
	refresh(2)
	signedIn, unreadable = "", nil
	refresh(2)
	if !slices.Equal(signIns, []string{"session_1", ""}) {
		t.Errorf("reported the sign-ins %q, want one report per change", signIns)
	}
}
