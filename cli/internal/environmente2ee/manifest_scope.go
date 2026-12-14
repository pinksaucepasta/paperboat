package environmente2ee

import (
	"bytes"
	"sort"
	"unicode/utf8"
)

func encodeScope(values map[string][]byte) ([]string, []byte, error) {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	if validateNames(names) != nil {
		return nil, nil, ErrInvalid
	}
	entries := make([]any, len(names))
	total := 0
	for i, name := range names {
		value := values[name]
		if len(value) > MaximumValueBytes || bytes.IndexByte(value, 0) >= 0 || !utf8.Valid(value) {
			return nil, nil, ErrInvalid
		}
		total += len(name) + len(value)
		entries[i] = []any{name, value}
	}
	raw, err := encode([]any{"paperboat.environment.scope-plaintext", uint64(1), entries})
	if err != nil || len(raw) > MaximumScopeBytes || total > MaximumScopeBytes {
		return nil, nil, ErrInvalid
	}
	return names, raw, nil
}

func decodeScope(raw []byte) (map[string][]byte, []string, error) {
	var v any
	if decodeCanonical(raw, MaximumScopeBytes, &v) != nil {
		return nil, nil, ErrInvalid
	}
	a, e := array(v, 3)
	if e != nil || requireDomain(a, "paperboat.environment.scope-plaintext", 1) != nil {
		return nil, nil, ErrInvalid
	}
	entries, e := arrayAny(a[2])
	if e != nil || len(entries) > MaximumVariables {
		return nil, nil, ErrInvalid
	}
	values := make(map[string][]byte, len(entries))
	names := make([]string, len(entries))
	for i, x := range entries {
		p, e := array(x, 2)
		if e != nil {
			return nil, nil, ErrInvalid
		}
		name, e1 := text(p[0])
		value, e2 := bytesValue(p[1], -1)
		if e1 != nil || e2 != nil || len(value) > MaximumValueBytes || bytes.IndexByte(value, 0) >= 0 || !utf8.Valid(value) {
			return nil, nil, ErrInvalid
		}
		names[i] = name
		values[name] = value
	}
	if validateNames(names) != nil {
		return nil, nil, ErrInvalid
	}
	return values, names, nil
}

var paddingBuckets = []int{1 << 10, 4 << 10, 16 << 10, 64 << 10, 256 << 10, 512 << 10}
