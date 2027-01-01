package tray

import "testing"

func TestTheSentReportRowSaysWhoGetsTheReference(t *testing.T) {
	const next = "Tell the admin of boat.example.test."
	if rows := reportItems(Report{Reference: "PB-7Q2-M9", Next: next}); len(rows) != 1 || rows[0].Tooltip != next {
		t.Fatalf("rows %+v", rows)
	}
}
