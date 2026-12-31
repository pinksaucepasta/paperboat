package tunnellease

import (
	"net/http"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// TestCarrierSourceJudgesAdmissionsOnTheServerClock: admissions live 2 minutes, so a machine with a
// skewed clock must still accept a fresh one.
func TestCarrierSourceJudgesAdmissionsOnTheServerClock(t *testing.T) {
	sent := time.Now()
	serverNow := sent.Add(-10 * time.Minute) // the server is 10 minutes behind this machine's clock
	serverclock.Observe(serverNow.UTC().Format(http.TimeFormat), sent, sent)
	t.Cleanup(func() { serverclock.Observe(time.Now().UTC().Format(http.TimeFormat), time.Now(), time.Now()) })
	source, err := NewMachineAttachmentSessionSource(MachineAttachmentSessionSourceConfig{StateRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	admissionExpires := serverNow.Add(2 * time.Minute)
	if !admissionExpires.After(source.clock().UTC()) {
		t.Fatalf("a fresh 2-minute admission reads as expired: source clock %s, expiry %s", source.clock().UTC(), admissionExpires.UTC())
	}
	if serverNow.Add(-time.Second).After(source.clock().UTC()) {
		t.Fatal("an admission that expired on the server reads as valid")
	}
}
