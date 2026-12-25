package containers

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// pbh waits for a replaced edge's whole shutdown (edge default -shutdown-timeout 2 m, drain 60 s);
// a shorter wait would remove the next container while the serving one still drains.
func TestHandoverOutlastsTheEdgeShutdown(t *testing.T) {
	const edgeShutdown = 2 * time.Minute
	if DrainTimeout <= edgeShutdown {
		t.Fatalf("DrainTimeout %v must exceed the edge shutdown %v", DrainTimeout, edgeShutdown)
	}
	if HandoverTimeout != StartupTimeout+DrainTimeout {
		t.Fatalf("HandoverTimeout %v", HandoverTimeout)
	}
	if StopTimeout <= DrainTimeout {
		t.Fatalf("StopTimeout %v must exceed the edge drain %v", StopTimeout, DrainTimeout)
	}
}

// Prod canary 12-05..12-11 (websocket close 1006): stopping paperboat-selfhost gave the edge docker stop --time 5,
// so open temporary tunnel websockets died 6 s later, mid-drain. Every stop now lets the edge drain: its container's
// stop timeout is DrainTimeout, and pbh's stop uses it instead of its own 5 s.
func TestStoppingTheEdgeContainerLetsItDrain(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(bin, "args")
	script := "#!/bin/sh\necho \"$@\" >> \"$FIXTURE_LOG\"\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FIXTURE_LOG", log)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	l := &Launcher{StateDir: t.TempDir()}
	if err := l.startContainerNamed(t.Context(), "tunnel", "image", "paperboat-pbh-test-tunnel"); err != nil {
		t.Fatal(err)
	}
	if err := removeOwnedContainer(t.Context(), "paperboat-pbh-test-tunnel", "owner", containerInfo{Owner: "owner", Running: true}); err != nil {
		t.Fatal(err)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	var run, stops []string
	for _, line := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
		switch {
		case strings.HasPrefix(line, "run "):
			run = append(run, line)
		case strings.HasPrefix(line, "stop "):
			stops = append(stops, line)
		}
	}
	if len(run) != 1 || len(stops) != 1 || stops[0] != "stop paperboat-pbh-test-tunnel" {
		t.Fatalf("docker run %q, stop %q: want one stop without --time", run, stops)
	}
	if want := "--stop-timeout " + strconv.Itoa(int(DrainTimeout/time.Second)) + " "; !strings.Contains(run[0], want) {
		t.Fatalf("edge run args %q lack %q", run[0], want)
	}
}
