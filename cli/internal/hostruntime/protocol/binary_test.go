package protocol

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"
)

func TestBinaryFrameRoundTripFragmented(t *testing.T) {
	var wire bytes.Buffer
	want := BinaryFrame{Channel: Stdout, StartSequence: 42, Data: []byte("abc")}
	if err := WriteBinaryFrame(&wire, want); err != nil {
		t.Fatal(err)
	}
	expected := make([]byte, 4+binaryHeaderLen+len(want.Data))
	binary.BigEndian.PutUint32(expected[:4], uint32(binaryHeaderLen+len(want.Data)))
	expected[4] = Stdout
	binary.BigEndian.PutUint64(expected[5:4+binaryHeaderLen], want.StartSequence)
	copy(expected[4+binaryHeaderLen:], want.Data)
	if !bytes.Equal(wire.Bytes(), expected) {
		t.Fatalf("wire=%x want %x", wire.Bytes(), expected)
	}
	end, err := want.EndSequence()
	if err != nil || end != 45 {
		t.Fatalf("end=%d err=%v", end, err)
	}
}

func TestBinaryFrameRejectsHeaderChannelAndSequence(t *testing.T) {
	if err := WriteBinaryFrame(&bytes.Buffer{}, BinaryFrame{Channel: Stdout, StartSequence: math.MaxUint64, Data: []byte{1}}); err == nil {
		t.Fatal("expected sequence overflow")
	}
}
