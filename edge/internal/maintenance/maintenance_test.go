package maintenance

import (
	"context"
	"path/filepath"
	"testing"
)

func TestStateSurvivesARestartAndEndsWhatIsUnderWay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "maintenance")
	s, err := Open(path)
	if err != nil || s.On() {
		t.Fatalf("a new edge: on %t, %v", s.On(), err)
	}
	changes := 0
	s.OnChange(func() { changes++ })
	under, release := s.Serving(context.Background())
	defer release()
	s.Answered(503, []byte("upstream failed"))
	s.Answered(200, nil)
	if s.On() || under.Err() != nil {
		t.Fatal("an ordinary failure closed the edge")
	}
	refusal := []byte(`{"error":{"code":"maintenance"}}`)
	s.Answered(503, refusal)
	s.Answered(503, refusal)
	if !s.On() || under.Err() == nil || changes != 1 {
		t.Fatalf("on %t, ended %v, changes %d", s.On(), under.Err(), changes)
	}
	again, err := Open(path)
	if err != nil || !again.On() {
		t.Fatalf("after a restart: %v", err)
	}
	if ctx, stop := again.Serving(context.Background()); ctx.Err() == nil {
		stop()
		t.Fatal("something is served after a restart during maintenance")
	}
	again.Answered(502, nil)
	if !again.On() {
		t.Fatal("a proxy without a server opened the edge")
	}
	again.Answered(401, nil)
	if again.On() {
		t.Fatal("a server that answers did not open the edge")
	}
	if last, err := Open(path); err != nil || last.On() {
		t.Fatalf("stored state after the end: %v", err)
	}
	var none *State
	if none.On() {
		t.Fatal("nil is on")
	}
}
