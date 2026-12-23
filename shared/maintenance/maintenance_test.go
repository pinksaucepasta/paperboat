package maintenance

import (
	"strings"
	"testing"
	"time"
)

func TestTheSentenceNamesAnEndAhead(t *testing.T) {
	zone := time.FixedZone("test", 5*3600+1800)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, zone)
	for name, c := range map[string]struct {
		end  time.Time
		now  time.Time
		want string
	}{
		"no end":    {now: now, want: "Paperboat is under maintenance."},
		"today":     {end: time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC), now: now, want: "Paperboat is under maintenance. We expect to be back around 14:30."},
		"in UTC":    {end: time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC), now: now.UTC(), want: "Paperboat is under maintenance. We expect to be back around 09:00 UTC."},
		"next day":  {end: time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC), now: now, want: "Paperboat is under maintenance. We expect to be back around 14:30 on 25 December."},
		"it passed": {end: now.Add(-time.Minute), now: now, want: "Paperboat is under maintenance."},
	} {
		n := Notice{}
		if !c.end.IsZero() {
			n.ExpectedEnd = &c.end
		}
		if got := n.Sentence(c.now); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestOnlyTheMaintenanceAnswerIsRead(t *testing.T) {
	body := `{"error":{"code":"maintenance","message":"x","request_id":"r","details":{"text":"Moving\n the\u001b[31m database","expected_end":"2026-12-24T09:00:00Z"}}}`
	n, ok := FromResponse(503, []byte(body))
	if !ok || n.Text != "Moving the [31m database" || n.ExpectedEnd == nil || n.ExpectedEnd.Hour() != 9 {
		t.Fatalf("%+v %v", n, ok)
	}
	for _, c := range []struct {
		status int
		body   string
	}{{502, body}, {503, strings.Replace(body, `"maintenance"`, `"service_busy"`, 1)}, {503, "<html>"}} {
		if _, ok := FromResponse(c.status, []byte(c.body)); ok {
			t.Errorf("%d %s taken for maintenance", c.status, c.body)
		}
	}
	if n, ok := FromResponse(503, []byte(`{"error":{"code":"maintenance","details":{"expected_end":7}}}`)); !ok || n != (Notice{}) {
		t.Fatalf("broken details: %+v %v", n, ok)
	}
}
