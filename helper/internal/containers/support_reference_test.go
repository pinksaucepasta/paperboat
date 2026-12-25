package containers

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// refusingServer answers every request 500 and records the Support-Reference header it received. When mint is set it
// answers under that reference instead of the sent one (a server that did not adopt it).
func refusingServer(t *testing.T, mint string) (dir string, sent *string) {
	t.Helper()
	return refusingServerWith(t, mint, 500, "")
}

// refusingServerWith is refusingServer answering status with body.
func refusingServerWith(t *testing.T, mint string, status int, body string) (dir string, sent *string) {
	t.Helper()
	sent = new(string)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*sent = r.Header.Get(supportref.Header)
		answered := *sent
		if mint != "" {
			answered = mint
		}
		w.Header().Set(supportref.Header, answered)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	dir = t.TempDir()
	tunnel := filepath.Join(dir, "tunnel")
	if err := os.Mkdir(tunnel, 0700); err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(tunnel, "control-ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal([]string{"-node-id", "n", "-control-url", server.URL})
	deployment, _ := json.Marshal(map[string]string{"control_url": server.URL, "control_ca_file": ca})
	for name, content := range map[string][]byte{"runtime.args": args, "deployment.json": deployment, "runtime.credential": []byte(strings.Repeat("c", 48))} {
		if err := os.WriteFile(filepath.Join(tunnel, name), content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir, sent
}

func TestServerRefusalCarriesTheReferenceTheRequestSent(t *testing.T) {
	dir, sent := refusingServer(t, "")
	reference := supportref.New()
	ctx := reporting.WithSupportReference(context.Background(), reference)
	update, err := OpenUpdateNode(dir)
	if err != nil {
		t.Fatal(err)
	}
	checks := map[string]func() error{
		"update report": func() error { return update.Report(ctx, "id", "failed", "d", "") },
		"port probe":    func() error { _, err := ProbePort(ctx, dir, "tcp", 1, ""); return err },
	}
	for name, call := range checks {
		*sent = ""
		err := call()
		if *sent != reference {
			t.Fatalf("%s sent Support-Reference %q, want the invocation's %q", name, *sent, reference)
		}
		if got := RequestReference(err); got != reference {
			t.Fatalf("%s error carries %q, want %q", name, got, reference)
		}
	}
}

func TestServerRefusalCarriesTheReferenceTheServerMinted(t *testing.T) {
	minted := supportref.New()
	dir, sent := refusingServer(t, minted)
	update, err := OpenUpdateNode(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = update.Check(context.Background(), "1", nil) // no invocation reference: one is minted and sent
	if !supportref.Valid(*sent) {
		t.Fatalf("request sent no valid Support-Reference: %q", *sent)
	}
	if got := RequestReference(err); got != minted {
		t.Fatalf("error carries %q, want the server's %q", got, minted)
	}
	var response ResponseError
	if !errors.As(err, &response) || response.Step != "check for an update" || strings.Contains(err.Error(), minted) {
		t.Fatalf("error must name its step and leave the reference to the one place that shows it: %v", err)
	}
}

// An answer that is not a valid support reference is not echoed, stored or shown: the one the request sent stands.
func TestServerRefusalIgnoresAnInvalidAnsweredReference(t *testing.T) {
	dir, sent := refusingServer(t, "not-a-reference")
	reference := supportref.New()
	update, err := OpenUpdateNode(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = update.Check(reporting.WithSupportReference(context.Background(), reference), "1", nil)
	if got := RequestReference(err); got != *sent || !supportref.Valid(got) {
		t.Fatalf("error carries %q, want the sent valid %q", got, *sent)
	}
	if strings.Contains(err.Error(), "not-a-reference") {
		t.Fatalf("invalid answer reached the error text: %v", err)
	}
}

// The update loop checks once a minute for as long as pbh runs: each check is its own request under its own
// reference, and the server's answer under it is what its error carries (the old text said "node readiness").
func TestUpdateCheckUsesAFreshReferenceEachCallAndNamesItsStep(t *testing.T) {
	dir, sent := refusingServer(t, "")
	update, err := OpenUpdateNode(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := reporting.WithSupportReference(context.Background(), supportref.New())
	_, first := update.Check(ctx, "1", nil)
	firstSent := *sent
	_, second := update.Check(ctx, "1", nil)
	if !supportref.Valid(firstSent) || firstSent == *sent || RequestReference(first) != firstSent || RequestReference(second) != *sent {
		t.Fatalf("checks sent %q then %q; errors carry %q and %q", firstSent, *sent, RequestReference(first), RequestReference(second))
	}
	if strings.Contains(first.Error(), "node readiness") || !strings.Contains(first.Error(), "check for an update") {
		t.Fatalf("update failure names the wrong step: %v", first)
	}
}

// A refused update floor (HTTP 426) names the reference the server answered under, like every other refusal.
func TestUpdateFloorRefusalCarriesTheAnsweredReferenceAndMessage(t *testing.T) {
	minted := supportref.New()
	dir, _ := refusingServerWith(t, minted, http.StatusUpgradeRequired, `{"error":{"message":"update with pbh update"}}`)
	update, err := OpenUpdateNode(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = update.Check(context.Background(), "1", nil)
	if !errors.Is(err, ErrUpdateRequired) || RequestReference(err) != minted || !strings.Contains(err.Error(), "update with pbh update") {
		t.Fatalf("426 lost its reference, kind or message: %v (reference %q)", err, RequestReference(err))
	}
}

// A step's failure report goes out under the reference its body carries, so shown = reported = stored.
func TestUpdateReportSendsItsBodyReferenceInTheHeader(t *testing.T) {
	dir, sent := refusingServer(t, "")
	update, err := OpenUpdateNode(dir)
	if err != nil {
		t.Fatal(err)
	}
	reference := supportref.New()
	err = update.Report(reporting.WithSupportReference(context.Background(), supportref.New()), "id", "failed", "d", reference)
	if *sent != reference || RequestReference(err) != reference {
		t.Fatalf("report header %q, error %q; want the body's %q", *sent, RequestReference(err), reference)
	}
}

// A 426 whose body carries no message (a proxy, empty) still says this release must be updated.
func TestUpdateFloorRefusalWithoutAMessageSaysWhatToDo(t *testing.T) {
	dir, _ := refusingServerWith(t, "", http.StatusUpgradeRequired, "")
	update, err := OpenUpdateNode(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = update.Check(context.Background(), "1", nil)
	if !errors.Is(err, ErrUpdateRequired) || !strings.Contains(err.Error(), ErrUpdateRequired.Error()) || !strings.Contains(err.Error(), "run `pbh update`") {
		t.Fatalf("empty 426 lost its what-to-do: %v", err)
	}
}
