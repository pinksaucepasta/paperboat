package reporting

import (
	"testing"
	"time"
)

func TestMinuteCounterBoundsEachWindow(t *testing.T) {
	var c MinuteCounter
	now := time.Unix(1000, 0)
	if !c.Take(now, 3, 2) || !c.Take(now, 3, 1) {
		t.Fatal("items within the limit were refused")
	}
	if c.Take(now.Add(59*time.Second), 3, 1) {
		t.Fatal("a fourth item passed in the same minute")
	}
	if c.Take(now, 3, 4) {
		t.Fatal("more items than the limit passed at once")
	}
	if !c.Take(now.Add(time.Minute), 3, 3) {
		t.Fatal("the next minute did not start a new window")
	}
	if c.Take(now.Add(time.Minute), 3, 1) {
		t.Fatal("a refused weighted take counted nothing, but the full window must still refuse")
	}
}
