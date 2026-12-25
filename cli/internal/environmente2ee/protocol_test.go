package environmente2ee

import (
	"bytes"
	"fmt"
	"testing"
)

// F21-170: a scope holds 256 KiB (MaximumScopeBytes) of names and values, however many variables that is.
func TestScopeIsBoundedByBytesNotByCount(t *testing.T) {
	scope := func(count, valueBytes int) map[string][]byte {
		values := make(map[string][]byte, count)
		for i := range count {
			values[fmt.Sprintf("VAR_%05d", i)] = bytes.Repeat([]byte{'v'}, valueBytes)
		}
		return values
	}
	for _, count := range []int{1000, 10000} {
		names, raw, err := encodeScope(scope(count, 10))
		if err != nil || len(names) != count {
			t.Fatalf("%d variables: %d names, %v", count, len(names), err)
		}
		if values, _, err := decodeScope(raw); err != nil || len(values) != count {
			t.Fatalf("decode of %d variables: %d, %v", count, len(values), err)
		}
	}
	// Seven maximum-size values (about 224 KiB) fit the 256 KiB scope; an eighth, with names, does not.
	if _, _, err := encodeScope(scope(7, MaximumValueBytes)); err != nil {
		t.Fatalf("a scope under 256 KiB: %v", err)
	}
	if _, _, err := encodeScope(scope(8, MaximumValueBytes)); err == nil {
		t.Fatal("a scope over 256 KiB was accepted")
	}
}
