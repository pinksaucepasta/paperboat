package diagnostics

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// A failure stays in the bundle's events after routine records have pushed it out of the ring they share.
func TestFailuresOutliveRoutineRecords(t *testing.T) {
	recorder, err := NewRecorder(DiskConfig{Directory: filepath.Join(t.TempDir(), "diagnostics"), OwnerUID: os.Geteuid(), MaximumBytes: 2 * MaximumRecordBytes, SegmentBytes: MaximumRecordBytes})
	if err != nil {
		t.Fatal(err)
	}
	defer recorder.Close()
	ctx := context.Background()
	if err := recorder.Record("daemon", "lost_thing", "error", map[string]string{"cause": "connection_reset"}); err != nil {
		t.Fatal(err)
	}
	for i := range 3000 {
		if err := recorder.Record("daemon", "lifecycle", "info", map[string]string{"state": "starting", "delta": strconv.Itoa(i)}); err != nil {
			t.Fatal(err)
		}
		if i%100 == 0 {
			if err := recorder.Flush(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := recorder.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	events, err := recorder.ReadDiskTail(ctx, maximumEventExport)
	if err != nil {
		t.Fatal(err)
	}
	if got := bytes.Count(events, []byte(`"lost_thing"`)); got != 1 {
		t.Fatalf("the failure is in the events %d times", got)
	}
}
