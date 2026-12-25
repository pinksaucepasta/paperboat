package environment

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
)

func TestVaultRecordsPutBoundsTheList(t *testing.T) {
	body := func(n int) []byte {
		return []byte(`{"operation_id":"x","records":[` + strings.TrimSuffix(strings.Repeat(`{"expected_revision":1,"envelope":"a"},`, n), ",") + `]}`)
	}
	var in VaultRecordsPut
	full := body(vaultprotocol.MaximumScopeRecords)
	if err := json.Unmarshal(full, &in); err != nil || len(in.Records) != vaultprotocol.MaximumScopeRecords {
		t.Fatalf("a full place: %d records, err %v", len(in.Records), err)
	}
	if again, err := json.Marshal(in); err != nil || !bytes.Equal(again, full) {
		t.Fatal("decoding changed the bytes the request digest is made from", err)
	}
	if err := json.Unmarshal(body(vaultprotocol.MaximumScopeRecords+1), &in); !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("one record too many: %v, want ErrLimitExceeded", err)
	}
	for _, raw := range []string{`{"records":[{"unknown":1}]}`, `{"records":{}}`, `{"records":"x"}`} {
		if err := json.Unmarshal([]byte(raw), &in); err == nil {
			t.Fatalf("%s was accepted", raw)
		}
	}
	if err := json.Unmarshal([]byte(`{"records":null}`), &in); err != nil || len(in.Records) != 0 {
		t.Fatalf("null list: %d records, err %v", len(in.Records), err)
	}
}
