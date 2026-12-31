package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
)

// pb send says where the files are and which machine has to be on, and pb send list says why they have not arrived.
func TestHeldSendsSayWhatTheyWaitFor(t *testing.T) {
	r := api.TeamInboxRequest{RequestID: "request_1", Status: "approved", Stored: true, SourceMachineID: "machine_1", HeldMachineID: "machine_1", HeldMachineName: "laptop",
		DestinationMachineName: "homelab", ExpiresAt: time.Date(2026, 12, 31, 12, 0, 0, 0, time.Local)}
	if got, want := heldSendText(r, api.UserMachine{Alias: "homelab"}), "Waiting on this machine for homelab (request_1). The files arrive when it is back online; this machine must be online then. They are kept until Dec 31 12:00."; got != want {
		t.Errorf("kept here:\n%s\nwant\n%s", got, want)
	}
	asked := r
	asked.Status, asked.HeldMachineID, asked.HeldMachineName = "pending", "machine_2", "nas"
	if got := heldSendText(r, api.UserMachine{Alias: "homelab", Online: true}); !strings.Contains(got, "The files arrive when Paperboat has started there; this machine must be online then.") {
		t.Errorf("to a computer whose Paperboat starts: %q", got)
	}
	if got := heldSendText(asked, api.UserMachine{Alias: "homelab"}); !strings.HasPrefix(got, "Waiting on nas for homelab's owner to accept (request_1).") || !strings.Contains(got, "both homelab and nas are online") {
		t.Errorf("kept on another machine until it is accepted: %s", got)
	}
	for waiting, want := range map[string]string{
		"uploading":            "cancel it and send again",
		"approval":             "waiting on this machine for homelab's owner to accept",
		"holder_offline":       "this machine, which keeps the files, is offline",
		"holder_signed_out":    "run `pb login` there",
		"destination_offline":  "waiting on this machine until homelab is back online",
		"destination_starting": "waiting on this machine until Paperboat has started on homelab",
		"delivering":           "on its way to homelab",
		"":                     "waiting for homelab",
	} {
		r.Waiting = waiting
		if got := waitingWords(r, "machine_1"); !strings.Contains(got, want) {
			t.Errorf("waiting %q = %q, want %q in it", waiting, got, want)
		}
	}
}

// A held send waits for a company sign-in that ran out; the machine's own service, with nobody watching, fails at once.
func TestHeldSendWaitsForTheCompanySignIn(t *testing.T) {
	asked := 0
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if asked++; asked > 2 {
			writeAPIData(t, w, api.AppDeliveryGrant{DeliveryID: "another"}) // ends the send right after the wait
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":{"code":"team_sso_required","message":"sign in","details":{"team_id":"acme"}}}`)
	}))
	defer backend.Close()
	client := api.New(backend.URL, config.Credential{AccessToken: "test-access", ExpiresAt: time.Now().Add(time.Hour)}, backend.Client())
	ctx := withTimings(t.Context(), func(timings *commandTimings) { timings.sendQueuePoll = time.Millisecond })
	var said []string
	move := func(waiting func(string)) error {
		return moveSealed(ctx, client, nil, "request_1", "", "box", filetransfer.Source{}, nil, waiting)
	}
	if err := move(nil); err == nil || strings.Contains(err.Error(), "does not match") || asked != 1 {
		t.Fatalf("with nobody watching: %v after %d tries", err, asked)
	}
	asked = 0
	if err := move(func(message string) { said = append(said, message) }); err == nil || !strings.Contains(err.Error(), "does not match") || asked != 3 {
		t.Fatalf("%v after %d tries", err, asked)
	}
	if len(said) != 1 || !strings.Contains(said[0], "`pb switch acme`") {
		t.Fatalf("said %q", said)
	}
}
