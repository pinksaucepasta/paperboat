package runtime

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
)

// A batch for a phone is held only under a credential that names that phone; the phone, never a terminal writer,
// is its delivery client.
func TestTransferCreateHoldsForTheSignedPhoneOnly(t *testing.T) {
	const machine, phone = "mch_host", "cli_phone"
	sender := server.Authorization{MachineID: machine, SourceMachineID: machine, UserID: "usr_1", ClientID: "cli_desktop", SessionID: "delivery_1", DeliveryClientID: phone}
	request := server.CreateFileTransferRequest{BatchID: "fb_1", SourceMachineID: machine, DestinationMachineID: phone, InitiatingUserID: "usr_1", SessionID: "delivery_1"}
	noWriter := func(string, string) (string, error) { return "", errors.New("no terminal writer") }

	if !transferCreateAllowed(machine, sender, request) {
		t.Fatal("a signed phone delivery was refused")
	}
	if client, err := deliveryClient(machine, sender, request, noWriter); err != nil || client != phone {
		t.Fatalf("delivery client = %q, %v; want the signed phone", client, err)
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
	// Without the claim, a held batch goes to the terminal session's writer as before, never to a named phone.
	plain := sender
	plain.DeliveryClientID = ""
	if _, err := deliveryClient(machine, plain, request, noWriter); err == nil {
		t.Fatal("an unsigned destination got a delivery client")
	}
	if client, err := deliveryClient(machine, sender, server.CreateFileTransferRequest{DestinationMachineID: machine}, noWriter); err != nil || client != "" {
		t.Fatalf("own Inbox delivery client = %q, %v", client, err)
	}
}

// The phone's collection credential only downloads: it cannot upload into the holding machine's own Inbox, which
// would skip the send checks (team approval, mode, size bound).
func TestTransferCreateRefusesAPhoneCollection(t *testing.T) {
	const machine, phone = "mch_host", "cli_phone"
	collect := server.Authorization{MachineID: machine, SourceMachineID: phone, UserID: "usr_1", ClientID: phone, SessionID: "delivery_1", TransferDirection: "receive"}
	for _, request := range []server.CreateFileTransferRequest{
		{BatchID: "fb_1", SourceMachineID: phone, DestinationMachineID: machine, InitiatingUserID: "usr_1", SessionID: "delivery_1"},
		{BatchID: "fb_2", SourceMachineID: phone, DestinationMachineID: "cli_other", InitiatingUserID: "usr_1", SessionID: "delivery_1"},
	} {
		if transferCreateAllowed(machine, collect, request) {
			t.Errorf("a collection credential created a batch for %s", request.DestinationMachineID)
		}
		send := collect
		send.TransferDirection = ""
		if request.DestinationMachineID == machine && !transferCreateAllowed(machine, send, request) {
			t.Error("the same binding as a send was refused; the test no longer isolates the direction")
		}
	}
}
