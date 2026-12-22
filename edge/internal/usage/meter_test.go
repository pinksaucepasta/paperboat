package usage

import (
	"crypto/ed25519"
	"testing"
	"time"
)

func TestMeterQueuesSignedAbsoluteReports(t *testing.T) {
	public, private, _ := ed25519.GenerateKey(nil)
	queue, _ := NewQueue(8, 1<<20)
	meter := &Meter{Node: "edge", Epoch: "epoch", Counters: NewCounters(), Queue: queue, KeyID: "usage-key", PrivateKey: private, Now: func() time.Time { return time.Unix(100, 0) }}
	if err := meter.Record("env", "route", 2, 10, 20, ""); err != nil {
		t.Fatal(err)
	}
	if err := meter.Record("env", "route", 2, 5, 0, ""); err != nil {
		t.Fatal(err)
	}
	if queue.Len() != 0 {
		t.Fatalf("queued=%d", queue.Len())
	}
	if err := meter.Flush(); err != nil {
		t.Fatal(err)
	}
	if queue.Len() != 2 {
		t.Fatalf("queued=%d", queue.Len())
	}
	for queue.Len() > 0 {
		report, _ := queue.Next()
		document, err := VerifySignedReport("usage-key", public, report.Payload)
		if err != nil || document.Bytes != report.Bytes || document.Key != report.Key {
			t.Fatalf("report = %+v document = %+v err=%v", report, document, err)
		}
		queue.Ack(report.OperationID)
	}
	if got := meter.Counters.Get(Key{Node: "edge", Epoch: "epoch", Environment: "env", Route: "route", Revision: 2, Direction: "ingress"}); got != 15 {
		t.Fatalf("ingress = %d", got)
	}
}

func TestMeterFlushesRestoredCountersWithoutPriorRecord(t *testing.T) {
	_, private, _ := ed25519.GenerateKey(nil)
	key := Key{Node: "edge", Epoch: "restored-epoch", Environment: "env", Route: "route", Revision: 3, Direction: "ingress"}
	counters := NewCounters()
	observedAt := time.Unix(100, 0).UTC()
	counters.addAt(key, 42, observedAt)
	queue, _ := NewQueue(2, 1<<20)
	meter := &Meter{Node: "edge", Epoch: "new-epoch", Counters: counters, Queue: queue, KeyID: "usage-key", PrivateKey: private, Now: func() time.Time { return time.Unix(200, 0).UTC() }}
	if err := meter.Flush(); err != nil {
		t.Fatal(err)
	}
	report, ok := queue.Next()
	if !ok || report.Key != key || report.Bytes != 42 || report.Interval[0] != observedAt {
		t.Fatalf("restored report = %+v, present=%v", report, ok)
	}
}

// A route that moves a few bytes every ten seconds is reported once a minute, one that moves a lot at once, and no byte
// is left out.
func TestMeterReportsTricklesOnceAMinute(t *testing.T) {
	_, private, _ := ed25519.GenerateKey(nil)
	queue, _ := NewQueue(8, 1<<20)
	now := time.Unix(1000, 0)
	meter := &Meter{Node: "edge", Epoch: "epoch", Counters: NewCounters(), Queue: queue, KeyID: "k", PrivateKey: private, Now: func() time.Time { return now }}
	reports, total := 0, uint64(0)
	second := func(n uint64) {
		t.Helper()
		if n > 0 {
			if err := meter.Record("env", "route", 1, n, 0, ""); err != nil {
				t.Fatal(err)
			}
		}
		if err := meter.FlushDue(); err != nil {
			t.Fatal(err)
		}
		for report, ok := queue.Next(); ok; report, ok = queue.Next() {
			reports, total = reports+1, report.Bytes
			queue.Ack(report.OperationID)
		}
		now = now.Add(time.Second)
	}
	for i := range 600 {
		if i%10 == 0 {
			second(200)
		} else {
			second(0)
		}
	}
	if reports != 10 {
		t.Fatalf("%d reports in ten minutes, want one a minute", reports)
	}
	if second(ReportBytes); reports != 11 {
		t.Fatalf("a large transfer waited for the minute: %d reports", reports)
	}
	for range 60 {
		second(0)
	}
	if total != 60*200+ReportBytes {
		t.Fatalf("reported %d bytes", total)
	}
}
