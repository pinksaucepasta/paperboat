package api

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
)

func TestNativeUsageSignsAuthenticatedReport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		operation := r.Header.Get("Idempotency-Key")
		if _, err := uuid.Parse(strings.TrimPrefix(operation, "operation_")); err != nil {
			t.Errorf("missing valid operation ID: %q", operation)
		}
		body, _ := io.ReadAll(r.Body)
		proof, err := base64.RawURLEncoding.DecodeString(r.Header.Get("X-Paperboat-Machine-Proof"))
		if err != nil || string(proof) != operation+"|POST|/v1/usage/native|"+string(body) || r.Header.Get("Authorization") != "Bearer machine-token" {
			t.Error("report must authenticate and sign its exact route and body")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"accepted":0,"rejected_indices":[]}}`)
	}))
	defer server.Close()
	client := New(server.URL, config.Credential{}, server.Client())
	client.SetMachineAuth(machineAuthTestSource{})
	if err := client.ReportNativeUsage(context.Background(), []NativeUsageReport{}, 0, 0, false); err != nil {
		t.Fatal(err)
	}
}

// The flow log has its own route under the same machine proof, and the host reads which flows the server refused.
func TestNativeFlowsSignsItsOwnRouteAndReadsTheReceipt(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		operation := r.Header.Get("Idempotency-Key")
		body, _ := io.ReadAll(r.Body)
		proof, err := base64.RawURLEncoding.DecodeString(r.Header.Get("X-Paperboat-Machine-Proof"))
		if err != nil || r.URL.Path != nativeflow.Path || string(proof) != operation+"|POST|"+nativeflow.Path+"|"+string(body) || !strings.Contains(string(body), `"dropped":3`) {
			t.Errorf("flow batch must authenticate and sign its exact route and body: path %s proof %q body %s err %v", r.URL.Path, proof, body, err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"rejected":[1],"later":true}}`)
	}))
	defer server.Close()
	client := New(server.URL, config.Credential{}, server.Client())
	client.SetMachineAuth(machineAuthTestSource{})
	receipt, err := client.ReportNativeFlows(context.Background(), nativeflow.Batch{Flows: []nativeflow.Flow{}, Dropped: 3})
	if err != nil || len(receipt.Rejected) != 1 || receipt.Rejected[0] != 1 {
		t.Fatalf("receipt = %+v, %v", receipt, err)
	}
}
