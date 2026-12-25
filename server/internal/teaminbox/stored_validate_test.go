package teaminbox

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

// PutStored checks parts against the row's count and total only: file sizes are sealed (L12).
func TestValidateStoredPartsMatchCountAndTotal(t *testing.T) {
	recipients := []wire.Recipient{{MachineID: "m1"}}
	part := func(index, file int, offset, plain int64) wire.Part {
		return wire.Part{Index: index, File: file, Offset: offset, Bytes: plain + 28, SHA256: strings.Repeat("cd", 32)}
	}
	meta := func(parts ...wire.Part) wire.Metadata {
		return wire.Metadata{WriterPublic: make([]byte, 32), Parts: parts, SealedKeys: map[string][]byte{"m1": make([]byte, hybridkem.Overhead+32)}}
	}
	for name, tc := range map[string]struct {
		count int
		total int64
		in    wire.Metadata
		ok    bool
	}{
		"two files":          {2, 15, meta(part(0, 0, 0, 5), part(1, 0, 5, 5), part(2, 1, 0, 5)), true},
		"empty file":         {2, 5, meta(part(0, 0, 0, 0), part(1, 1, 0, 5)), true},
		"total mismatch":     {2, 16, meta(part(0, 0, 0, 5), part(1, 0, 5, 5), part(2, 1, 0, 5)), false},
		"missing last file":  {3, 15, meta(part(0, 0, 0, 5), part(1, 0, 5, 5), part(2, 1, 0, 5)), false},
		"skipped file":       {3, 10, meta(part(0, 0, 0, 5), part(1, 2, 0, 5)), false},
		"first not file 0":   {2, 5, meta(part(0, 1, 0, 5)), false},
		"file past count":    {1, 10, meta(part(0, 0, 0, 5), part(1, 1, 0, 5)), false},
		"offset gap":         {1, 10, meta(part(0, 0, 0, 5), part(1, 0, 6, 5)), false},
		"back to older file": {2, 15, meta(part(0, 0, 0, 5), part(1, 1, 0, 5), part(2, 0, 5, 5)), false},
		"no count":           {0, 0, meta(part(0, 0, 0, 0)), false},
	} {
		if err := validateStored(tc.count, tc.total, tc.in, recipients); (err == nil) != tc.ok {
			t.Errorf("%s: err=%v, want ok=%v", name, err, tc.ok)
		}
	}
}
