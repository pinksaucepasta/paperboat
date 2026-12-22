package runtime

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	hosttransfer "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/storedmanifest"
	"github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

// A batch for an app is held only under a credential that names that app; the app, never a terminal writer,
// is its delivery client.
func TestTransferCreateHoldsForTheSignedAppOnly(t *testing.T) {
	const machine, app = "mch_host", "cli_app"
	sender := server.Authorization{MachineID: machine, SourceMachineID: machine, UserID: "usr_1", ClientID: "cli_desktop", SessionID: "delivery_1", DeliveryClientID: app}
	request := server.CreateFileTransferRequest{BatchID: "fb_1", SourceMachineID: machine, DestinationMachineID: app, InitiatingUserID: "usr_1", SessionID: "delivery_1"}
	noWriter := func(string, string) (string, error) { return "", errors.New("no terminal writer") }

	if !transferCreateAllowed(machine, sender, request) {
		t.Fatal("a signed app delivery was refused")
	}
	fromApp, itsRequest := sender, request // another phone of the account sends it, as its own endpoint
	fromApp.SourceMachineID, fromApp.ClientID, itsRequest.SourceMachineID = "cli_phone", "cli_phone", "cli_phone"
	if !transferCreateAllowed(machine, fromApp, itsRequest) || transferCreateAllowed(machine, fromApp, request) {
		t.Fatal("a phone's upload for another phone is not held under its own source alone")
	}
	if client, err := deliveryClient(machine, sender, request, noWriter); err != nil || client != app {
		t.Fatalf("delivery client = %q, %v; want the signed app", client, err)
	}
	for name, change := range map[string]func(*server.Authorization, *server.CreateFileTransferRequest){
		"another destination": func(_ *server.Authorization, r *server.CreateFileTransferRequest) {
			r.DestinationMachineID = "cli_other"
		},
		"another session":       func(_ *server.Authorization, r *server.CreateFileTransferRequest) { r.SessionID = "delivery_2" },
		"another machine":       func(a *server.Authorization, _ *server.CreateFileTransferRequest) { a.MachineID = "mch_other" },
		"another source":        func(_ *server.Authorization, r *server.CreateFileTransferRequest) { r.SourceMachineID = "mch_other" },
		"another sending user":  func(_ *server.Authorization, r *server.CreateFileTransferRequest) { r.InitiatingUserID = "usr_2" },
		"no session in request": func(_ *server.Authorization, r *server.CreateFileTransferRequest) { r.SessionID = "" },
	} {
		a, r := sender, request
		change(&a, &r)
		if transferCreateAllowed(machine, a, r) {
			t.Errorf("%s: create allowed", name)
		}
	}
	// Without the claim, a held batch goes to the terminal session's writer as before, never to a named app.
	plain := sender
	plain.DeliveryClientID = ""
	if _, err := deliveryClient(machine, plain, request, noWriter); err == nil {
		t.Fatal("an unsigned destination got a delivery client")
	}
	if client, err := deliveryClient(machine, sender, server.CreateFileTransferRequest{DestinationMachineID: machine}, noWriter); err != nil || client != "" {
		t.Fatalf("own Inbox delivery client = %q, %v", client, err)
	}
}

// The app's collection credential only downloads: it cannot upload into the holding machine's own Inbox, which
// would skip the send checks (team approval, mode, size bound).
func TestTransferCreateRefusesAAppCollection(t *testing.T) {
	const machine, app = "mch_host", "machine_phone"
	collect := server.Authorization{MachineID: machine, SourceMachineID: app, UserID: "usr_1", ClientID: "cli_app", DeliveryClientID: app, SessionID: "delivery_1", TransferDirection: "receive"}
	for _, request := range []server.CreateFileTransferRequest{
		{BatchID: "fb_1", SourceMachineID: app, DestinationMachineID: machine, InitiatingUserID: "usr_1", SessionID: "delivery_1"},
		{BatchID: "fb_2", SourceMachineID: app, DestinationMachineID: "cli_other", InitiatingUserID: "usr_1", SessionID: "delivery_1"},
	} {
		if transferCreateAllowed(machine, collect, request) {
			t.Errorf("a collection credential created a batch for %s", request.DestinationMachineID)
		}
		send := collect
		send.TransferDirection, send.DeliveryClientID = "", ""
		if request.DestinationMachineID == machine && !transferCreateAllowed(machine, send, request) {
			t.Error("the same binding as a send was refused; the test no longer isolates the direction")
		}
	}
}

// A teammate's credential names the sealed list by its digest: only exactly that list, opened with its key, is admitted.
func TestApprovedFilesAcceptsOnlyTheSealedList(t *testing.T) {
	one, two := strings.Repeat("a", 64), strings.Repeat("b", 64)
	key := bytes.Repeat([]byte{5}, 32)
	sealed, digest, err := storedmanifest.SealManifest("request_1", []storedfiles.File{{Basename: "a.txt", Size: 1, SHA256: one}, {Basename: "b.txt", Size: 2, SHA256: two}}, key)
	if err != nil {
		t.Fatal(err)
	}
	manifestKey, err := storedmanifest.ManifestKey(key)
	if err != nil {
		t.Fatal(err)
	}
	authorization := server.Authorization{RequestID: "request_1", RequestHash: digest, ApprovedFiles: 2, ApprovedBytes: 3}
	batch := func() server.CreateFileTransferRequest {
		return server.CreateFileTransferRequest{SealedManifest: sealed, ManifestKey: slices.Clone(manifestKey),
			Files: []hosttransfer.File{{Basename: "a.txt", Size: 1, SHA256: one}, {Basename: "b.txt", Size: 2, SHA256: two}}}
	}
	if !approvedFiles(authorization, batch()) {
		t.Fatal("the approved list was refused")
	}
	for name, change := range map[string]func(*server.CreateFileTransferRequest){
		"another name":  func(r *server.CreateFileTransferRequest) { r.Files[0].Basename = "c.txt" },
		"another size":  func(r *server.CreateFileTransferRequest) { r.Files[0].Size = 9 },
		"another hash":  func(r *server.CreateFileTransferRequest) { r.Files[0].SHA256 = two },
		"another order": func(r *server.CreateFileTransferRequest) { slices.Reverse(r.Files) },
		"one file less": func(r *server.CreateFileTransferRequest) { r.Files = r.Files[:1] },
		"another key":   func(r *server.CreateFileTransferRequest) { r.ManifestKey[0] ^= 1 },
		"no manifest":   func(r *server.CreateFileTransferRequest) { r.SealedManifest = nil },
	} {
		request := batch()
		change(&request)
		if approvedFiles(authorization, request) {
			t.Errorf("%s: admitted", name)
		}
	}
	// The list is the sender's own, but the person approved another number of files or another size.
	fewer, smaller := authorization, authorization
	fewer.ApprovedFiles, smaller.ApprovedBytes = 1, 2
	if approvedFiles(fewer, batch()) || approvedFiles(smaller, batch()) {
		t.Error("more files or bytes than approved were admitted")
	}
}
