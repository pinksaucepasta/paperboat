//go:build darwin || linux || windows

package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
