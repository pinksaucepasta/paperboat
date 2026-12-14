package teaminbox

import (
	"errors"
	serverconfig "github.com/pinksaucepasta/paperboat/server/internal/config"
	"strings"
	"testing"
	"time"
)

// manifestDigest is the test-side statement of the deleted ManifestDigest wrapper: the digest canonicalFiles
// computes under the default transfer policy.
func manifestDigest(files []File) (string, error) {
	_, digest, err := canonicalFiles(files, serverconfig.Default().Access.FileTransfer)
	return digest, err
}

func TestManifestDigestBindsImmutableMetadata(t *testing.T) {
	digest := strings.Repeat("a", 64)
	files := []File{{Basename: "report.txt", Size: 7, SHA256: digest}}
	first, err := manifestDigest(files)
	if err != nil {
		t.Fatal(err)
	}
	second, err := manifestDigest([]File{{Basename: "other.txt", Size: 7, SHA256: digest}})
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("substituted filename retained the approval digest")
	}
	third, err := manifestDigest([]File{{Basename: "report.txt", Size: 8, SHA256: digest}})
	if err != nil {
		t.Fatal(err)
	}
	if first == third {
		t.Fatal("substituted size retained the approval digest")
	}
	if _, err := manifestDigest([]File{{Basename: "boundary", Size: serverconfig.Default().Access.FileTransfer.AutomaticMaxBatchBytes, SHA256: digest}}); err != nil {
		t.Fatalf("a file at the automatic bound denied: %v", err)
	}
}

func TestManifestRejectsUnsafeOrUnboundedMetadata(t *testing.T) {
	validDigest := strings.Repeat("0", 64)
	for _, files := range [][]File{
		nil,
		{{Basename: "../secret", Size: 1, SHA256: validDigest}},
		{{Basename: "secret\nname", Size: 1, SHA256: validDigest}},
		{{Basename: "secret", Size: -1, SHA256: validDigest}},
		{{Basename: "oversized", Size: MaximumFileBytes + 1, SHA256: validDigest}},
		{{Basename: "overflow", Size: 1<<63 - 1, SHA256: validDigest}},
		{{Basename: "secret", Size: 1, SHA256: "not-a-digest"}},
	} {
		if _, err := manifestDigest(files); !errors.Is(err, ErrInvalid) {
			t.Fatalf("manifestDigest(%+v) error = %v", files, err)
		}
	}
	tooMany := make([]File, serverconfig.Default().Access.FileTransfer.MaxBatchFiles+1)
	for i := range tooMany {
		tooMany[i] = File{Basename: "file", SHA256: validDigest}
	}
	if _, err := manifestDigest(tooMany); !errors.Is(err, ErrInvalid) {
		t.Fatalf("too many files error = %v", err)
	}
}

func TestRequestInputRequiresBoundedExactIdentity(t *testing.T) {
	now := time.Date(2026, 9, 12, 0, 0, 0, 0, time.UTC)
	valid := RequestInput{RequestID: "tir_1", OperationID: "op_1", SenderAccount: "usr_1", SourceMachineID: "machine_1", DestinationMachineID: "machine_2", BatchID: "batch_1", ExpiresAt: now.Add(time.Hour)}
	if !validInput(valid, now) {
		t.Fatal("valid input rejected")
	}
	valid.DestinationMachineID = "invalid machine"
	if validInput(valid, now) {
		t.Fatal("malformed machine identity accepted")
	}
	valid.DestinationMachineID = "machine_2"
	valid.ExpiresAt = now.Add(MaximumLifetime + time.Second)
	if validInput(valid, now) {
		t.Fatal("unbounded lifetime accepted")
	}
}
