package runtime

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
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
