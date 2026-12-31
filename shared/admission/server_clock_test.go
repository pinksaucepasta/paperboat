package admission

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// Admission deadlines are server-issued expiries, judged on the server clock: a machine clock 10 min off
// must neither refuse a live credential nor admit an expired one.
func TestAdmissionJudgesDeadlinesOnTheServerClock(t *testing.T) {
	t.Cleanup(func() { serverclock.Observe(time.Now().UTC().Format(http.TimeFormat), time.Now(), time.Now()) })
	for name, clientAhead := range map[string]time.Duration{"client 10 min ahead": 10 * time.Minute, "client 10 min behind": -10 * time.Minute} {
		t.Run(name, func(t *testing.T) {
			serverclock.Observe(time.Now().Add(-clientAhead).UTC().Format(http.TimeFormat), time.Now(), time.Now())
			fresh, stale := serverclock.Now().Add(time.Minute), serverclock.Now().Add(-time.Minute)
			lease, err := Admit(context.Background(), fresh, nil)
			if err != nil {
				t.Fatalf("fresh server credential refused: %v", err)
			}
			lease.Close()
			if _, err := Admit(context.Background(), stale, nil); !errors.Is(err, ErrExpired) {
				t.Fatalf("expired server credential admitted: %v", err)
			}
			staged, err := Stage(context.Background(), fresh)
			if err != nil {
				t.Fatalf("staging refused a fresh server credential: %v", err)
			}
			if _, err := staged.Accept(); err != nil {
				t.Fatalf("accept refused a fresh server credential: %v", err)
			}
			staged.Abort()
		})
	}
}
