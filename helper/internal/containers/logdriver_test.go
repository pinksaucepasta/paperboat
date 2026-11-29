package containers

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLogDriverArgs(t *testing.T) {
	for _, c := range []struct {
		journald   bool
		capability string
		want       []string
	}{
		{true, "tunnel", []string{"--log-driver", "journald", "--log-opt", "tag=paperboat-edge"}},
		{true, "relay", []string{"--log-driver", "journald", "--log-opt", "tag=paperboat-relay"}},
		{false, "tunnel", []string{"--log-driver", "json-file", "--log-opt", "max-size=50m", "--log-opt", "max-file=5"}},
		{false, "relay", []string{"--log-driver", "json-file", "--log-opt", "max-size=50m", "--log-opt", "max-file=5"}},
	} {
		if got := logDriverArgs(c.journald, c.capability); !reflect.DeepEqual(got, c.want) {
			t.Errorf("logDriverArgs(%v, %q) = %q, want %q", c.journald, c.capability, got, c.want)
		}
	}
}

func TestJournaldUnavailableWithoutSocket(t *testing.T) {
	old := journalSocket
	journalSocket = filepath.Join(t.TempDir(), "missing")
	defer func() { journalSocket = old }()
	if journaldAvailable(context.Background()) {
		t.Fatal("journald reported available without its socket; the start must fall back to json-file")
	}
}

// startContainerNamed passes the journald driver when the daemon and host have it, and rotated json-file otherwise.
func TestStartContainerLogDriver(t *testing.T) {
	for _, journald := range []bool{true, false} {
		bin := t.TempDir()
		log := filepath.Join(bin, "args")
		plugins := `["json-file"]`
		if journald {
			plugins = `["journald","json-file"]`
		}
		script := "#!/bin/sh\nif [ \"$1\" = info ]; then echo '" + plugins + "'; exit 0; fi\necho \"$@\" >> \"$FIXTURE_LOG\"\n"
		if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FIXTURE_LOG", log)
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		socket := filepath.Join(t.TempDir(), "journal.sock")
		listener, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		old := journalSocket
		journalSocket = socket
		l := &Launcher{StateDir: t.TempDir()}
		err = l.startContainerNamed(t.Context(), "tunnel", "image", "paperboat-pbh-test-edge")
		journalSocket = old
		listener.Close()
		if err != nil {
			t.Fatal(err)
		}
		runs, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		want := " --log-driver json-file --log-opt max-size=50m --log-opt max-file=5 "
		if journald {
			want = " --log-driver journald --log-opt tag=paperboat-edge "
		}
		if !strings.Contains(string(runs), want) || !strings.HasPrefix(string(runs), "run ") {
			t.Fatalf("journald=%v: docker run args %q, want %q", journald, runs, want)
		}
	}
}
