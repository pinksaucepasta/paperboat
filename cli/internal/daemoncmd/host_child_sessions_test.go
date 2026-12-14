package daemoncmd

import (
	"bufio"
	"os"
	"testing"
)

// A missing sessions process is asked of paperboatd on the supervisor pipe, so it is started (and logged) the one
// way paperboatd starts it; run by hand there is nobody to ask, and the error says so.
func TestHostChildAsksPaperboatdForTheSessionsProcess(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	if err := requestSessions(writer); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(reader).ReadString('\n')
	if err != nil || line != "sessions\n" {
		t.Fatalf("the supervisor pipe carried %q, %v; want the sessions request", line, err)
	}
	if err := requestSessions(nil); err == nil {
		t.Fatal("a host child without paperboatd reported the sessions process as asked for")
	}
}
