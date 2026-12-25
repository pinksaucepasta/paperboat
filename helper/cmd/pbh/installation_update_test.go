package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// The server may be away just when a task ends, because the task replaces it. What a task said is told until the server has it, a
// task that died is told as failed, and no task is started twice or beside another one.
func TestATasksLastWordReachesTheServer(t *testing.T) {
	dir := t.TempDir()
	var heard installation.UpdateReport
	var task *installation.UpdateTask
	away := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if away {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		heard = installation.UpdateReport{}
		if err := json.NewDecoder(r.Body).Decode(&heard); err != nil || heard.Validate() != nil {
			t.Errorf("the report: %+v %v", heard, err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": installation.UpdateAnswer{Task: task}})
	}))
	defer server.Close()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m := containers.Machine{ID: "machine", Key: key, ServerURL: server.URL, Parts: []installation.Part{installation.Console}}
	var started []string
	running := false
	f := &updateFollower{dir: dir, out: io.Discard, active: func(context.Context) bool { return running },
		start: func(_ context.Context, task installation.UpdateTask) error {
			started = append(started, task.ID)
			running = true
			return nil
		}}
	ask := func(wantBusy bool, wantTask string) {
		t.Helper()
		busy, err := f.ask(t.Context(), m)
		if (err != nil) != away || busy != wantBusy {
			t.Fatalf("busy %v, %v", busy, err)
		}
		said := ""
		if heard.Task != nil {
			said = heard.Task.ID + " " + heard.Task.State
		}
		if !away && said != wantTask {
			t.Fatalf("the server heard %q, want %q", said, wantTask)
		}
	}
	ask(false, "")
	task = &installation.UpdateTask{ID: "one", Kind: installation.TaskUpdate, Version: "2026.12.02.1"}
	ask(true, "")
	ask(true, "one running")
	if len(started) != 1 {
		t.Fatalf("started %v", started)
	}
	// It ends while the server is away.
	running = false
	if err := writeTask(dir, installation.TaskReport{ID: "one", State: installation.TaskSucceeded}); err != nil {
		t.Fatal(err)
	}
	away = true
	ask(true, "")
	away, task = false, nil
	ask(false, "one succeeded")
	ask(false, "")
	// The next one dies without a word.
	task = &installation.UpdateTask{ID: "two", Kind: installation.TaskUpdate, Version: "2026.12.02.1"}
	ask(true, "")
	running, task = false, nil
	ask(false, "two failed")
	// While an update is halfway nothing else starts, and this machine does not say yet that it runs the new version.
	installed := version
	t.Cleanup(func() { version = installed })
	version = "2026.12.01.1"
	if err := keepInstallation(dir, unfinishedUpdate{To: "2026.12.02.1"}, nil); err != nil {
		t.Fatal(err)
	}
	version = "2026.12.02.1"
	task = &installation.UpdateTask{ID: "three", Kind: installation.TaskUpdate, Version: "2026.12.02.1"}
	ask(true, "")
	if heard.Version != "2026.12.01.1" || len(started) != 2 {
		t.Fatalf("halfway it says %s and started %v", heard.Version, started)
	}
}

// The server gives this machine as long as its settings make the update take.
func TestTheServerHearsHowLongAnUpdateIsWatched(t *testing.T) {
	useSettings(t, "PAPERBOAT_UPGRADE_HOLD=23h\nPAPERBOAT_UPGRADE_STEPS=10,50\n")
	f := &updateFollower{dir: t.TempDir(), out: io.Discard}
	f.look(t.Context(), true)
	if f.server.HoldSeconds != 23*3600 || f.server.TrafficSteps != 3 {
		t.Errorf("%d steps of %d s, want 10%%, 50%% and 100%% of 23 hours", f.server.TrafficSteps, f.server.HoldSeconds)
	}
}
