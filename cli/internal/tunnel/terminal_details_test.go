package tunnel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

type detailsDialer struct {
	open, most, dials atomic.Int32
	dial              func(ctx context.Context, machine string) error
}

func (d *detailsDialer) DialTerminalDetails(ctx context.Context, info resolver.ConnectInfo, _ string, sessions []string) (Conn, error) {
	d.dials.Add(1)
	now := d.open.Add(1)
	defer d.open.Add(-1)
	for most := d.most.Load(); now > most && !d.most.CompareAndSwap(most, now); most = d.most.Load() {
	}
	if err := d.dial(ctx, info.MachineID); err != nil {
		return nil, err
	}
	var answer terminaldetails.Answer
	for _, id := range append(sessions, "not_asked") {
		answer.Sessions = append(answer.Sessions, terminaldetails.Session{SessionID: id, State: "running", Title: "on " + info.MachineID})
	}
	raw, err := json.Marshal(answer)
	return &sshStreamConn{ReadWriteCloser: answerStream{bytes.NewReader(raw)}}, err
}

// A list over many machines asks a few at a time and one machine once at a time, and a machine that never answers does
// not hold the others back past the budget.
func TestReadTerminalDetailsIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		grants := []terminaldetails.Grant{{MachineID: "m0", SessionIDs: []string{"extra"}}}
		for i := range 40 {
			grants = append(grants, terminaldetails.Grant{MachineID: fmt.Sprintf("m%d", i), SessionIDs: []string{fmt.Sprintf("s%d", i)}})
		}
		busy := map[string]*atomic.Int32{}
		for i := range 40 {
			busy[fmt.Sprintf("m%d", i)] = &atomic.Int32{}
		}
		dialer := &detailsDialer{dial: func(ctx context.Context, machine string) error {
			if busy[machine].Add(1) > 1 {
				t.Errorf("%s was asked twice at once", machine)
			}
			defer busy[machine].Add(-1)
			if machine == "m7" {
				<-ctx.Done()
				return ctx.Err()
			}
			time.Sleep(100 * time.Millisecond)
			return nil
		}}
		start := time.Now()
		details := ReadTerminalDetails(t.Context(), dialer, grants)
		if took := time.Since(start); took > terminalDetailsBudget {
			t.Errorf("took %v", took)
		}
		if len(details) != 40 || details["s3"].Title != "on m3" || details["extra"].Title != "on m0" {
			t.Errorf("%d answers: %v", len(details), details)
		}
		if _, ok := details["s7"]; ok {
			t.Error("a machine that never answered has details")
		}
		if most := dialer.most.Load(); most > terminalDetailsMachines {
			t.Errorf("%d machines asked at once", most)
		}
		synctest.Wait()
	})
}
