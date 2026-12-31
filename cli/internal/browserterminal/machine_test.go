package browserterminal

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
)

func TestMachineModeOffersOnlyMachineRequests(t *testing.T) {
	var hello struct {
		Capabilities []string `json:"capabilities"`
	}
	if json.Unmarshal(helloPayload(connectionModeMachine), &hello) != nil || strings.Join(hello.Capabilities, ",") != "terminal.v1,health.v1,"+machinechannel.Capability {
		t.Fatalf("machine hello=%v", hello.Capabilities)
	}
}

// The console connects with mode "machine" for a machine's Inbox; the connect check once refused it.
func TestEveryConnectionModeIsAccepted(t *testing.T) {
	for _, mode := range []string{"terminal", "inspector", "recording", "machine"} {
		if !validConnectionMode(mode) {
			t.Errorf("mode %q refused", mode)
		}
	}
	if validConnectionMode("other") || validConnectionMode("") {
		t.Error("an unknown mode was accepted")
	}
}

// A range is whole only when exactly the declared bytes arrived in order.
func TestMachineRangeTakesExactlyItsBytes(t *testing.T) {
	answer := machinechannel.InboxRange{Name: "a", Size: 10, Etag: "e", Offset: 4, Length: 6}
	r := newMachineRange(answer, 3, 4, 100)
	if r == nil || !r.add(protocol.TerminalOutputFrame{StartSequence: 4, Data: []byte("4567")}) {
		t.Fatal("the first frame was refused")
	}
	select {
	case <-r.done:
		t.Fatal("whole after four of six bytes")
	default:
	}
	for name, bad := range map[string]protocol.TerminalOutputFrame{"repeated": {StartSequence: 4, Data: []byte("4")}, "gap": {StartSequence: 9, Data: []byte("9")}, "too long": {StartSequence: 8, Data: []byte("89x")}, "empty": {StartSequence: 8}} {
		if r.add(bad) {
			t.Errorf("%s frame accepted", name)
		}
	}
	if !r.add(protocol.TerminalOutputFrame{StartSequence: 8, Data: []byte("89")}) || string(r.data) != "456789" {
		t.Fatalf("data %q", r.data)
	}
	<-r.done
	if end := newMachineRange(machinechannel.InboxRange{Size: 10, Offset: 10}, 4, 10, 100); end == nil {
		t.Fatal("a read at the end was refused")
	} else {
		<-end.done
	}
	for name, bad := range map[string]machinechannel.InboxRange{"another offset": {Size: 10, Offset: 5, Length: 5}, "short without cause": {Size: 10, Offset: 4, Length: 2}, "over the file": {Size: 5, Offset: 4, Length: 6}} {
		if newMachineRange(bad, 3, 4, 100) != nil {
			t.Errorf("%s accepted", name)
		}
	}
	if newMachineRange(answer, 0, 4, 100) != nil {
		t.Error("an answer without a stream accepted")
	}
}

func TestMachineFailureMessagesAreAuthored(t *testing.T) {
	if code, _ := browserMachineFailure("capability_disabled"); code != "inbox_unavailable" {
		t.Fatalf("capability_disabled -> %q", code)
	}
	if code, _ := browserMachineFailure("secret prose from the machine"); code != "machine_failed" {
		t.Fatalf("unknown code passed through: %q", code)
	}
}
