package audit

import (
	"encoding/binary"
	"errors"
	"slices"
	"testing"
	"time"
)

func sampleRows() []Row {
	id := "0f8fad5b-d9cb-469f-a165-70867728950e"
	return []Row{
		{Head: Head{Sequence: 7, CreatedAt: time.UnixMicro(1_790_000_000_000_001), EventType: "machine.access_started", ActorUserID: "user_" + id,
			ActorEmail: "Ada@Example.test", ResourceID: id + id, TargetName: "Ünï\ncode \x01\x02", Result: "success", Targets: `[{"id":"machine_1","type":"machine"}]`}, ID: "event_" + id, Changes: `[{"field":"role","before":"member","after":"admin"}]`, Metadata: `{"a": "` + id + `", "b": "line\nbreak"}`},
		// Earlier than the one before it: sequences and times are only nearly in the same order.
		{Head: Head{Sequence: 9, CreatedAt: time.UnixMicro(1_789_999_999_000_000), EventType: "x", ActorUserID: "user_" + id, Result: "denied",
			ResourceID: "7C9E6679-7425-40DE-944B-E07FC1F90AE7"}, ID: "event_7c9e6679-7425-40de-944b-e07fc1f90ae7", UserAgent: "almost-0f8fad5b-d9cb-469f-a165-70867728950"},
	}
}

func TestChunkReadsBack(t *testing.T) {
	rows := sampleRows()
	data, err := encodeChunk(rows)
	if err != nil {
		t.Fatal(err)
	}
	back, err := decodeChunk(data, nil)
	if err != nil || !slices.EqualFunc(back, rows, sameRow) {
		t.Fatalf("read back %+v, %v; want %+v", back, err, rows)
	}
	if back, err = decodeChunk(data, func(e *Head) bool { return e.Result == "denied" }); err != nil || len(back) != 1 || !sameRow(back[0], rows[1]) {
		t.Fatalf("the denied event reads back as %+v, %v", back, err)
	}
	if back, err = decodeChunk(data, func(*Head) bool { return false }); err != nil || len(back) != 0 {
		t.Fatalf("no event was asked for: %+v, %v", back, err)
	}
	// A column added later is empty in the chunks written before it.
	all := tailColumns
	defer func() { tailColumns = all }()
	tailColumns = all[:len(all)-1]
	if data, err = encodeChunk(rows); err != nil {
		t.Fatal(err)
	}
	tailColumns = all
	if back, err = decodeChunk(data, nil); err != nil || back[0].Changes != "" || back[0].Metadata != rows[0].Metadata {
		t.Fatalf("chunk without the last column: %+v, %v", back, err)
	}
}

func TestDamagedChunkIsAnError(t *testing.T) {
	data, err := encodeChunk(sampleRows())
	if err != nil {
		t.Fatal(err)
	}
	for n := range data {
		if _, err := decodeChunk(data[:n], nil); !errors.Is(err, errChunk) {
			t.Fatalf("the first %d bytes: %v", n, err)
		}
		flipped := slices.Clone(data)
		flipped[n] ^= 0xff
		_, _ = decodeChunk(flipped, nil) // never panics
	}
	if _, err := decodeChunk(append(binary.AppendUvarint(nil, 1<<40), data...), nil); !errors.Is(err, errChunk) {
		t.Fatalf("too many events: %v", err)
	}
}

func TestTermsHoldWhatFiltersAsk(t *testing.T) {
	rows := sampleRows()
	rows[0].Metadata, rows[1].RequestID = `{"request_id":"request_1"}`, "request_2"
	got := terms(rows)
	for _, id := range []string{"request_1", "request_2"} { // a search for a request opens only the chunks that name it
		var read Read
		if read.OfRequest(id); len(read.terms) != 1 || !slices.Contains(got, read.terms[0][0]) {
			t.Errorf("the chunk is not found by %s: %v", id, read.terms)
		}
	}
	for _, want := range []int32{Term(TermType, "machine"), Term(TermType, "machine.access_started"), Term(TermActor, "ada@example.test"), Term(TermResult, "denied"), Term(TermResource, "machine_1")} {
		if !slices.Contains(got, want) {
			t.Errorf("term %d is missing", want)
		}
	}
	if slices.Contains(got, Term(TermType, "machine.access")) {
		t.Error("a type is found by half a word")
	}
}
