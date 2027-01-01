package errorreport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
)

// Every lost link is in the local record with its facts; a streak sends one event per reason, and a link that held ends it.
func TestALostLinkIsRecordedOncePerStreak(t *testing.T) {
	transport := streakReporter(t)
	var local []Fault
	t.Cleanup(InstallFaultObserver(func(_ context.Context, f Fault) { local = append(local, f) }))
	lose := func(loss LinkLoss) {
		Current().CaptureLinkLoss(t.Context(), t.Name(), loss, &net.OpError{Op: "read", Net: "udp", Addr: &net.UDPAddr{IP: net.IPv4(203, 0, 113, 7), Port: 41641}, Err: errors.New("link to 203.0.113.7:41641 ended")})
	}
	short := LinkLoss{Reason: "reset", Path: "relay", Up: 2 * time.Second, Silent: time.Second, App: "foreground"}
	for range 5 {
		lose(short)
	}
	if len(transport.events) != 1 || transport.events[0].Tags["error_type"] != "reset" || transport.events[0].Tags["error_chain"] != "errorString,path_relay,up_2s,silent_1s,row_1,foreground" {
		t.Fatalf("five losses in a row sent %d events: %+v", len(transport.events), transport.events)
	}
	if len(local) != 5 || local[4].ErrorChain[4] != "row_5" {
		t.Fatalf("local record: %+v", local)
	}
	for _, seen := range []any{local, transport.events[0]} {
		if text := fmt.Sprintf("%+v", seen); strings.Contains(text, "203.0.113") || strings.Contains(text, "41641") {
			t.Fatalf("the record names an address: %s", text)
		}
	}
	if report, ok := serverReport(transport.events[0]); !ok || report.ErrorType != "reset" || len(report.ErrorChain) != 6 {
		t.Fatalf("a person's own server would not take it: %+v", report)
	}
	lose(LinkLoss{Reason: "no_reply", Up: time.Second, Silent: -1, App: "background"})
	if chain := transport.events[1].Tags["error_chain"]; !strings.HasSuffix(chain, "path_unknown,up_1s,row_6,background") {
		t.Fatalf("second reason: %s", chain)
	}
	held := short
	held.Up = time.Minute
	lose(held)
	if len(transport.events) != 3 {
		t.Fatalf("a link that held did not end the streak: %d events", len(transport.events))
	}
	// A network change that one new link clears is not sent.
	held.Reason, held.Expected = "network_changed", true
	lose(held)
	if len(transport.events) != 3 || len(local) != 8 {
		t.Fatalf("one network change sent an event: %d events, %d local", len(transport.events), len(local))
	}
}

func TestLinkEndReason(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{&quic.IdleTimeoutError{}, "no_reply"},
		{&quic.StatelessResetError{}, "other_process"},
		{&quic.ApplicationError{Remote: true}, "goodbye"},
		{&quic.ApplicationError{Remote: true, ErrorCode: 2}, "refused"},
		{&quic.StreamError{ErrorCode: 3}, "reset"},
		{fmt.Errorf("read: %w", io.EOF), "ended_by_peer"},
	} {
		if got := LinkEndReason(errors.Join(errors.New("transport lost"), c.err)); got != c.want {
			t.Errorf("%T: %s, want %s", c.err, got, c.want)
		}
	}
}
