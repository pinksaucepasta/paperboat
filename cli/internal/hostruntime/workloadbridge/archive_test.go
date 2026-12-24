package workloadbridge

import (
	"encoding/json"
	"testing"
)

// Every new terminal waits for the ordinary archive read, so its request stays one that an owner of another version takes.
func TestTheOrdinaryArchiveRequestNamesOnlyTheGeneration(t *testing.T) {
	for held, want := range map[bool]string{false: `{"generation":"g"}`, true: `{"generation":"g","held":true}`} {
		if got, err := json.Marshal(archiveRequest{"g", held}); err != nil || string(got) != want {
			t.Fatalf("request = %s, %v; want %s", got, err, want)
		}
	}
}
