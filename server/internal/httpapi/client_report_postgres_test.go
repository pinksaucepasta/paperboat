package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/clientreport"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

// reportFixture is a self-hosted server's router with those limits, and the service that stores its reports.
func reportFixture(t *testing.T, perMachine, perAccount int) (tokenWorkspaceFixture, *supportreport.Service) {
	t.Helper()
	var reports *supportreport.Service
	f := newTokenWorkspaceFixture(t, func(store *db.DB, opts *Options) {
		records, err := supportreport.NewSQLStore(store)
		if err == nil {
			reports, err = supportreport.New(records, supportreport.Config{})
		}
		if err != nil {
			t.Fatal(err)
		}
		opts.SupportReports, opts.Features = reports, []string{serverfeature.ClientReports}
		opts.Config.RateLimits.ClientReportMachinePerHour, opts.Config.RateLimits.ClientReportAccountPerHour = perMachine, perAccount
	})
	return f, reports
}

func aClientReport() clientreport.Report {
	return clientreport.Report{SupportReference: supportreport.NewReference(), Component: clientreport.App, Release: "paperboat-mobile:2026.12.26.0", Operation: "connect",
		Stage: "peer_connect", Code: "transport_failed", Cause: "connection_refused", ErrorType: "OpError", ErrorChain: []string{"OpError", "Errno"}, Errno: 111,
		SourceFile: "cli/appcore/core.go", SourceFunction: "Core.boom", SourceLine: 12}
}

func reportJSON(t *testing.T, report clientreport.Report) string {
	t.Helper()
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// A self-hosted server takes its clients' error reports into the records its admin panel's Errors page reads, each as
// the reporter's own, and refuses everything that is not one.
func TestClientReportsAreStoredAsTheReportersOwn(t *testing.T) {
	f, reports := reportFixture(t, 100, 100)
	other := f
	other.user += "_other"
	f.exec(t, `INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, other.user)
	mine := f.credentials(t, workspace.Scope{ID: "personal"})["pb session"]
	theirs := other.credentials(t, workspace.Scope{ID: "personal"})["pb session"]
	// theirs is the app's sign-in, with what it may do.
	f.exec(t, `UPDATE cli_client_sessions SET scopes=string_to_array($2,' ') WHERE user_id=$1`, other.user, strings.Join(testAppScopes, " "))
	const path = clientreport.Path

	refused := reportJSON(t, aClientReport())
	for name, change := range map[string]func(*clientreport.Report){
		"code":      func(r *clientreport.Report) { r.Code = "ada_failed" },
		"operation": func(r *clientreport.Report) { r.Operation = "ada" },
		"stage":     func(r *clientreport.Report) { r.Stage = "ada" },
		"component": func(r *clientreport.Report) { r.Component = "paperboat-server" },
		"path":      func(r *clientreport.Report) { r.SourceFile = "/home/ada/secret.go" },
		"type":      func(r *clientreport.Report) { r.ErrorType = "open secret.txt" },
	} {
		report := aClientReport()
		report.SupportReference = refusedReference
		change(&report)
		if status, code, _ := f.do(t, http.MethodPost, path, mine, reportJSON(t, report)); status != http.StatusBadRequest || code != "validation_failed" {
			t.Errorf("a report with an unknown %s: %d %s", name, status, code)
		}
	}
	if status, code, _ := f.do(t, http.MethodPost, path, mine, refused[:len(refused)-1]+strings.Repeat(" ", clientreport.MaxBytes)+"}"); status != http.StatusBadRequest || code != "invalid_request" {
		t.Errorf("a report that is too large: %d %s", status, code)
	}
	if status, _, _ := f.do(t, http.MethodPost, path, "not-a-sign-in", refused); status != http.StatusUnauthorized {
		t.Errorf("a report without a sign-in: %d", status)
	}

	// The same reference from two accounts stays two records, each its reporter's own.
	report := aClientReport()
	for _, session := range []string{mine, theirs} {
		if status, code, body := f.do(t, http.MethodPost, path, session, reportJSON(t, report)); status != http.StatusNoContent {
			t.Fatalf("a valid report: %d %s %s", status, code, body)
		}
	}
	reports.Flush(t.Context())
	for _, owner := range []string{f.user, other.user} {
		records, err := reports.Lookup(t.Context(), owner, owner, report.SupportReference, false)
		if err != nil || len(records) != 1 {
			t.Fatalf("%s has %d records, %v", owner, len(records), err)
		}
		got := records[0]
		if got.Component != report.Component || got.Release != report.Release || got.Operation != report.Operation || got.Stage != report.Stage || got.Code != report.Code ||
			got.Cause != report.Cause || got.ErrorType != report.ErrorType || got.Errno != report.Errno || got.SourceFile != report.SourceFile || got.SourceLine != report.SourceLine || got.At.IsZero() {
			t.Fatalf("stored %+v", got)
		}
	}
	var refusedRows int
	if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT count(*) FROM support_report_occurrences WHERE support_reference=$1`, refusedReference).Scan(&refusedRows); err != nil || refusedRows != 0 {
		t.Fatalf("%d refused reports were stored, %v", refusedRows, err)
	}
}

const refusedReference = "support_01234567-89ab-4def-8123-456789abcdef"

func TestClientReportsAreLimitedPerSignInAndAccount(t *testing.T) {
	f, _ := reportFixture(t, 2, 3)
	send := func(session string) int {
		t.Helper()
		status, _, _ := f.do(t, http.MethodPost, clientreport.Path, session, reportJSON(t, aClientReport()))
		return status
	}
	credentials := f.credentials(t, workspace.Scope{ID: "personal"})
	first, second := credentials["pb session"], f.session(t, credentials["token"])
	for i, step := range []struct {
		session string
		want    int
	}{{first, 204}, {first, 204}, {first, 429}, {second, 204}, {second, 429}} {
		if got := send(step.session); got != step.want {
			t.Fatalf("report %d: %d, want %d", i+1, got, step.want)
		}
	}
}

// The hosted service has no intake: its clients report to our tracker.
func TestOnlyAServerWithTheFeatureTakesClientReports(t *testing.T) {
	f := newTokenWorkspaceFixture(t, func(store *db.DB, opts *Options) {
		records, err := supportreport.NewSQLStore(store)
		if err != nil {
			t.Fatal(err)
		}
		if opts.SupportReports, err = supportreport.New(records, supportreport.Config{}); err != nil {
			t.Fatal(err)
		}
	})
	session := f.credentials(t, workspace.Scope{ID: "personal"})["pb session"]
	if status, _, _ := f.do(t, http.MethodPost, clientreport.Path, session, reportJSON(t, aClientReport())); status != http.StatusNotFound {
		t.Fatalf("status %d, want 404", status)
	}
}

type reportStore struct{ records []supportreport.Record }

func (s *reportStore) Save(_ context.Context, r supportreport.Record) error {
	s.records = append(s.records, r)
	return nil
}
func (*reportStore) Lookup(context.Context, string, string, string, bool) ([]supportreport.Record, error) {
	return nil, nil
}
func (*reportStore) Cleanup(context.Context) error { return nil }

// A paired machine's background service has no sign-in: its identity and proof over the exact body stand for it, and
// the report is its owner's.
func TestAMachineReportsWithItsIdentity(t *testing.T) {
	store := &reportStore{}
	reports, err := supportreport.New(store, supportreport.Config{})
	if err != nil {
		t.Fatal(err)
	}
	body := reportJSON(t, aClientReport())
	verifier := machineProofVerifierFunc(func(_ context.Context, identity string, proof []byte, method, path string, signed []byte) (controlplane.MachineRequestClaims, error) {
		if identity != "id" || string(proof) != "proof" || method != http.MethodPost || path != clientreport.Path || string(signed) != body {
			return controlplane.MachineRequestClaims{}, controlplane.ProofRejection{Reason: "proof_signature_invalid"}
		}
		return controlplane.MachineRequestClaims{MachineID: "machine_one", UserID: "user_owner", OperationID: "op"}, nil
	})
	handler := clientReport(reports, nil, verifier, ratelimit.NewPerHour(2, 2, 10), ratelimit.NewPerHour(10, 10, 10))
	send := func(proof, operation, body string) int {
		r := httptest.NewRequest(http.MethodPost, clientreport.Path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Paperboat-Machine-Identity", "id")
		r.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString([]byte(proof)))
		r.Header.Set("Idempotency-Key", operation)
		w := httptest.NewRecorder()
		handler(w, r)
		return w.Code
	}
	for i, step := range []struct {
		proof, operation, body string
		want                   int
	}{{"forged", "op", body, 401}, {"proof", "another", body, 401}, {"proof", "op", body + " ", 401}, {"proof", "op", body, 204}, {"proof", "op", body, 204}, {"proof", "op", body, 429}} {
		if got := send(step.proof, step.operation, step.body); got != step.want {
			t.Fatalf("report %d: %d, want %d", i+1, got, step.want)
		}
	}
	reports.Flush(t.Context())
	if len(store.records) != 2 || store.records[0].OwnerID != "user_owner" || store.records[0].Component != clientreport.App {
		t.Fatalf("records %+v", store.records)
	}
}
