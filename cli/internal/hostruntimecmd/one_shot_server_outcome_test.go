package hostruntimecmd

import (
	"context"
	"encoding/base64"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
)

// serverBootstrapOutcome returns the error shape produced by a real control
// plane response, which wraps the outcome with its HTTP diagnostic cause.
func serverBootstrapOutcome(t *testing.T, status int, code string) error {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":{"code":"` + code + `","message":"server outcome"}}`))
	}))
	t.Cleanup(server.Close)
	config := bootstrap.Config{ServerURL: server.URL, Alias: "laptop", WorkspaceRoot: shorttemp.Dir(t), Verifier: base64.RawURLEncoding.EncodeToString(make([]byte, 32)), PublicIdentityKey: base64.RawURLEncoding.EncodeToString(make([]byte, 32)), HTTP: server.Client()}
	_, err := bootstrap.RecoverMaterial(context.Background(), config, false)
	if err == nil {
		t.Fatal("server outcome was accepted")
	}
	return err
}

// A fresh pairing is one request when its answer carries the installation; an answer without it is followed by the
// request for it. A journal whose pairing the server never got (unknown verifier) creates it.
func TestOneShotFreshPairingTakesTheInstallationOfItsAnswer(t *testing.T) {
	now := time.Now().UTC()
	server := "https://api.example.test"
	publicKey := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	token := "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567ABCDEFGHIJKLMNOP"
	for _, answered := range []bool{true, false} {
		root := shorttemp.Dir(t)
		resume, resumeErr := bootstrap.LoadResume(root, server, publicKey, token, "Laptop", now)
		requests := ""
		operations := testOneShotResumeOperations(now)
		issued := testClientBootstrapMaterial(server, now.Add(time.Hour))
		operations.WaitForMaterial = func(context.Context, bootstrap.Config, time.Time, time.Duration) (bootstrap.Material, error) {
			requests += "wait "
			return issued, nil
		}
		operations.CreatePairing = func(context.Context, bootstrap.Config) (bootstrap.Pairing, error) {
			requests += "create "
			pairing := bootstrap.Pairing{ID: "pairing", UserCode: "CODE", ExpiresAt: now.Add(time.Hour)}
			if answered {
				pairing.Installation = &issued
			}
			return pairing, nil
		}
		material, journal, err := resumeOneShotEnrollment(context.Background(), testOneShotResumeInput(root, server, publicKey, token, resume, resumeErr), operations)
		if err != nil || material.UserMachineID != "mch_client" || journal.Material == nil {
			t.Fatalf("answered=%t: material=%q journaled=%t err=%v", answered, material.UserMachineID, journal.Material != nil, err)
		}
		if want := map[bool]string{true: "create ", false: "create wait "}[answered]; requests != want {
			t.Fatalf("answered=%t: requests %q, want %q", answered, requests, want)
		}
	}
}

func TestOneShotResumeCreatesPairingAfterServerUnknownVerifier(t *testing.T) {
	now := time.Now().UTC()
	root := shorttemp.Dir(t)
	server := "https://api.example.test"
	publicKey := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	token := "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567ABCDEFGHIJKLMNOP"
	unknown := serverBootstrapOutcome(t, http.StatusGone, "user_machine_installation_unavailable")
	resume, resumeErr := bootstrap.LoadResume(root, server, publicKey, token, "Laptop", now)
	if !bootstrap.OnlyOutcome(resumeErr, bootstrap.ErrResumeNotFound) {
		t.Fatalf("resume error = %v", resumeErr)
	}
	resume = bootstrap.NewResumeRecord(server, publicKey, token, "Laptop", "verifier-012345678901234567890123456789", now.Add(15*time.Minute))
	resume.PairingStarted, resumeErr = true, nil
	createCalls, waitCalls := 0, 0
	operations := testOneShotResumeOperations(now)
	operations.WaitForMaterial = func(context.Context, bootstrap.Config, time.Time, time.Duration) (bootstrap.Material, error) {
		waitCalls++
		if waitCalls == 1 {
			return bootstrap.Material{}, unknown
		}
		return testClientBootstrapMaterial(server, now.Add(time.Hour)), nil
	}
	operations.CreatePairing = func(context.Context, bootstrap.Config) (bootstrap.Pairing, error) {
		createCalls++
		return bootstrap.Pairing{ID: "pairing", UserCode: "CODE", ExpiresAt: now.Add(time.Hour)}, nil
	}
	input := testOneShotResumeInput(root, server, publicKey, token, resume, resumeErr)
	material, _, err := resumeOneShotEnrollment(context.Background(), input, operations)
	if err != nil {
		t.Fatalf("resumed pairing stopped at the first server poll: %v", err)
	}
	if material.UserMachineID != "mch_client" || createCalls != 1 {
		t.Fatalf("material=%#v create=%d", material, createCalls)
	}
	if !bootstrap.OnlyOutcome(serverBootstrapOutcome(t, http.StatusGone, "user_machine_pairing_expired"), bootstrap.ErrPairingExpired, bootstrap.ErrPairingDenied) {
		t.Fatal("expired server outcome was not classified")
	}
	if bootstrap.OnlyOutcome(serverBootstrapOutcome(t, http.StatusServiceUnavailable, "temporarily_unavailable"), bootstrap.ErrInstallationUnavailable) {
		t.Fatal("unavailable service was classified as an unknown verifier")
	}
}
