package teaminbox

import (
	"bytes"
	"errors"
	serverconfig "github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/storedfiles"
	"testing"
	"time"
)

// sealedList stands in for a sender's sealed file list: the server reads only its length and digest.
func sealedList() []byte { return bytes.Repeat([]byte{7}, 1052) }

func TestListDigestBindsTheSealedList(t *testing.T) {
	policy := serverconfig.Default().Access.FileTransfer
	in := RequestInput{SealedManifest: sealedList(), FileCount: 1, TotalBytes: policy.AutomaticMaxBatchBytes}
	first, err := listDigest(in, policy)
	if err != nil {
		t.Fatalf("a send at the automatic bound denied: %v", err)
	}
	in.SealedManifest = bytes.Repeat([]byte{8}, 1052)
	if second, err := listDigest(in, policy); err != nil || first == second {
		t.Fatal("a substituted list retained the approval digest", err)
	}
	if own, err := listDigest(RequestInput{FileCount: 1, TotalBytes: 7}, policy); err != nil || own != "" {
		t.Fatalf("own machine digest = %q, %v", own, err)
	}
}

func TestListDigestRejectsUnboundedOrForeignMetadata(t *testing.T) {
	policy := serverconfig.Default().Access.FileTransfer
	valid := func() RequestInput {
		return RequestInput{SourceMachineID: "machine_1", DestinationMachineID: "machine_2", SealedManifest: sealedList(), FileCount: 1, TotalBytes: 5,
			SealedKeys: map[string][]byte{"machine_2": {1}}, WriterPublic: make([]byte, 32)}
	}
	if _, err := listDigest(valid(), policy); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*RequestInput){
		"no files":            func(in *RequestInput) { in.FileCount = 0 },
		"too many files":      func(in *RequestInput) { in.FileCount = policy.MaxBatchFiles + 1 },
		"negative total":      func(in *RequestInput) { in.TotalBytes = -1 },
		"oversized total":     func(in *RequestInput) { in.TotalBytes = MaximumTotalBytes + 1 },
		"short list":          func(in *RequestInput) { in.SealedManifest = make([]byte, storedfiles.SealedManifestOverhead) },
		"oversized list":      func(in *RequestInput) { in.SealedManifest = make([]byte, storedfiles.MaxSealedManifestBytes+1) },
		"keys without list":   func(in *RequestInput) { in.SealedManifest = nil },
		"keys without writer": func(in *RequestInput) { in.WriterPublic = nil },
		"short writer":        func(in *RequestInput) { in.WriterPublic = make([]byte, 31) },
		"third machine":       func(in *RequestInput) { in.SealedKeys["machine_3"] = []byte{1} },
		"empty key":           func(in *RequestInput) { in.SealedKeys["machine_2"] = nil },
		"oversized key":       func(in *RequestInput) { in.SealedKeys["machine_2"] = make([]byte, storedfiles.MaxSealedKeyBytes+1) },
	} {
		in := valid()
		edit(&in)
		if _, err := listDigest(in, policy); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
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
