package controlplane

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/clientreport"
)

// A node reports as itself: the program is the one its credential is for, whatever the report says. Text outside the fixed
// words is refused, and the nodes a person brings are bounded per node and together, apart from the server owner's.
func TestNodeReportsAreTheCredentialsOwnAndBounded(t *testing.T) {
	f := newDrainHeartbeatFixture(t)
	f.service.SetNodeCredentials(scopedNodeCredential{node: f.node})
	f.service.SetNodeReports(nil) // no tracker: taken and dropped
	setNode := func(capability, scope string) {
		t.Helper()
		for _, statement := range []string{`DELETE FROM paperboat.selfhost_installations WHERE node_id=$1`,
			`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) VALUES($1,$1,decode(md5($1)||md5($1),'hex'),decode(md5($1)||md5($1),'hex'),'test','report fixture','` + capability + `','` + scope + `','` + scope + `',$1,true)`} {
			if _, err := f.store.SQL().ExecContext(t.Context(), statement, f.node); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.selfhost_installations WHERE node_id=$1`, f.node)
	})
	setNode("relay", "account")
	valid := clientreport.NodeReport{Report: clientreport.Report{SupportReference: "support_01234567-89ab-4def-8123-456789abcdef", Component: "paperboat-server", Release: "2026.12.31.0",
		Operation: "service_lifecycle", Stage: "serve", Code: "service_failed", Cause: "internal", ErrorType: "error"}}
	handler := f.service.Handler()
	send := func(credential string, change func(*clientreport.NodeReport)) int {
		t.Helper()
		report := valid
		if change != nil {
			change(&report)
		}
		body, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, clientreport.NodePath, strings.NewReader(string(body)))
		r.Header.Set("Authorization", "Bearer "+credential)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}
	if status := send("another", nil); status != http.StatusUnauthorized {
		t.Fatalf("without a node's credential: %d", status)
	}
	if status := send("credential", nil); status != http.StatusUnauthorized {
		t.Fatalf("with the shared credential, which names no node: %d", status)
	}
	if status := send("node-secret", func(r *clientreport.NodeReport) { r.Stage = "visitor.example.test" }); status != http.StatusBadRequest {
		t.Fatalf("with a host name: %d", status)
	}
	if status := send("node-secret", nil); status != http.StatusNoContent {
		t.Fatalf("a node's report: %d", status)
	}
	taken := 0
	for range nodeReportsBurst + 5 {
		if send("node-secret", nil) == http.StatusNoContent {
			taken++
		}
	}
	if taken != nodeReportsBurst-2 {
		t.Fatalf("%d more were taken, want %d", taken, nodeReportsBurst-2)
	}

	// Another node of the same person has its own limit, until the person's is used up; the server owner's nodes have no such second one.
	total := func(scope string) (taken int) {
		f.service.SetNodeReports(nil)
		setNode("tunnel", scope)
		for range 3 {
			for range nodeReportsBurst {
				if send("node-secret", nil) == http.StatusNoContent {
					taken++
				}
			}
			f.service.nodeReports.nodes = nil // as another node would find it
		}
		return taken
	}
	if got := total("account"); got != peoplesReportsBurst {
		t.Fatalf("a person's nodes: %d taken, want %d", got, peoplesReportsBurst)
	}
	if got := total("global"); got != 3*nodeReportsBurst {
		t.Fatalf("the server owner's nodes: %d taken, want %d", got, 3*nodeReportsBurst)
	}
}
