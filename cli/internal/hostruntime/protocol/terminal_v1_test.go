package protocol

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

func TestTerminalV1FramesRoundTrip(t *testing.T) {
	inputWire, err := EncodeTerminalInput(TerminalInputFrame{StreamID: 7, Sequence: 9, Data: []byte{0, 1, 0xff}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	input, err := DecodeTerminalInput(inputWire)
	if err != nil || input.StreamID != 7 || input.Sequence != 9 || !bytes.Equal(input.Data, []byte{0, 1, 0xff}) {
		t.Fatalf("input = %#v, %v", input, err)
	}

	outputWire, err := EncodeTerminalOutput(TerminalOutputFrame{Channel: TerminalStderr, StreamID: 8, StartSequence: 10, Data: []byte("err")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	output, err := DecodeTerminalOutput(outputWire)
	if err != nil || output.Channel != TerminalStderr || output.StreamID != 8 || output.StartSequence != 10 || string(output.Data) != "err" {
		t.Fatalf("output = %#v, %v", output, err)
	}

	ackWire, err := EncodeTerminalACK(TerminalACKFrame{StreamID: 9, NextSequence: 123}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := DecodeTerminalACK(ackWire)
	if err != nil || ack.StreamID != 9 || ack.NextSequence != 123 {
		t.Fatalf("ack = %#v, %v", ack, err)
	}

	resizeWire, err := EncodeTerminalResize(TerminalResizeFrame{StreamID: 10, Columns: 120, Rows: 40, Sequence: 2}, nil)
	if err != nil {
		t.Fatal(err)
	}
	resize, err := DecodeTerminalResize(resizeWire)
	if err != nil || resize.StreamID != 10 || resize.Columns != 120 || resize.Rows != 40 || resize.Sequence != 2 {
		t.Fatalf("resize = %#v, %v", resize, err)
	}
	eofWire, err := EncodeTerminalEOF(TerminalEOFFrame{StreamID: 11, Sequence: 3}, nil)
	if err != nil {
		t.Fatal(err)
	}
	eof, err := DecodeTerminalEOF(eofWire)
	if err != nil || eof.StreamID != 11 || eof.Sequence != 3 {
		t.Fatalf("eof = %#v, %v", eof, err)
	}
}

func TestTerminalScreenCheckpointFrameRoundTrip(t *testing.T) {
	data := append([]byte{1}, bytes.Repeat([]byte("\x1b[48;2;126;58;242mpurple"), 500)...)
	wire, err := EncodeTerminalOutputGated(TerminalOutputFrame{Channel: TerminalScreenCheckpoint, StreamID: 7, StartSequence: 123, Data: data}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	frame, err := DecodeTerminalOutput(wire)
	if err != nil || frame.Channel != TerminalScreenCheckpoint || frame.StartSequence != 123 || !bytes.Equal(frame.Data, data) {
		t.Fatalf("checkpoint frame channel=%d sequence=%d size=%d err=%v", frame.Channel, frame.StartSequence, len(frame.Data), err)
	}
}

func TestTerminalOutputAdaptiveCompression(t *testing.T) {
	data := bytes.Repeat([]byte("agent output with ansi \x1b[32mready\x1b[0m\r\n"), 200)
	wire, err := EncodeTerminalOutputGated(TerminalOutputFrame{Channel: TerminalStdout, StreamID: 3, StartSequence: 41, Data: data}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := binary.BigEndian.Uint32(wire[15:19])
	if wire[2] != TerminalOutputZstd || got != uint32(len(data)) {
		t.Fatalf("encoding=%d declared=%d", wire[2], got)
	}
	frame, err := DecodeTerminalOutput(wire)
	if err != nil || frame.StartSequence != 41 || !bytes.Equal(frame.Data, data) {
		t.Fatalf("frame=%#v err=%v", frame, err)
	}
}

func TestTerminalOutputAdaptiveRawFallback(t *testing.T) {
	wire, err := EncodeTerminalOutputGated(TerminalOutputFrame{Channel: TerminalStdout, StreamID: 1, Data: []byte("prompt")}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if wire[2] != TerminalOutputRaw || len(wire) != terminalOutputHeaderLen+6 {
		t.Fatalf("wire=%x", wire)
	}
}

func TestTerminalOutputRejectsDeclaredLengthAndTrailingData(t *testing.T) {
	wire, err := EncodeTerminalOutputGated(TerminalOutputFrame{Channel: TerminalStdout, StreamID: 1, Data: bytes.Repeat([]byte("x"), 4096)}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	badLength := append([]byte(nil), wire...)
	binary.BigEndian.PutUint32(badLength[15:19], 4095)
	if _, err := DecodeTerminalOutput(badLength); err == nil {
		t.Fatal("declared-length mismatch accepted")
	}
	if _, err := DecodeTerminalOutput(append(wire, 0)); err == nil {
		t.Fatal("trailing data accepted")
	}
	emptyEncoder, err := zstd.NewWriter(nil, zstd.WithEncoderCRC(false))
	if err != nil {
		t.Fatal(err)
	}
	emptyFrame := emptyEncoder.EncodeAll([]byte("x"), nil)
	emptyEncoder.Close()
	if _, err := DecodeTerminalOutput(append(wire, emptyFrame...)); err == nil {
		t.Fatal("concatenated empty frame accepted")
	}
}

func TestTerminalOutputChecksumFrameDecodesExactly(t *testing.T) {
	data := bytes.Repeat([]byte("checksum"), 300)
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderCRC(true))
	if err != nil {
		t.Fatal(err)
	}
	payload := encoder.EncodeAll(data, nil)
	encoder.Close()
	wire, err := EncodeTerminalOutput(TerminalOutputFrame{Channel: TerminalStdout, StreamID: 1, Encoding: TerminalOutputZstd, UncompressedLength: uint32(len(data)), Data: payload}, nil)
	if err != nil {
		t.Fatal(err)
	}
	frame, err := DecodeTerminalOutput(wire)
	if err != nil || !bytes.Equal(frame.Data, data) {
		t.Fatalf("frame=%#v err=%v", frame, err)
	}
}

func TestTerminalOutputRejectsDictionaryFrame(t *testing.T) {
	dictionary := []byte("paperboat terminal dictionary content that must never be negotiated")
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderDictRaw(7, dictionary))
	if err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat(dictionary, 32)
	payload := encoder.EncodeAll(data, nil)
	encoder.Close()
	wire, err := EncodeTerminalOutput(TerminalOutputFrame{Channel: TerminalStdout, StreamID: 1, Encoding: TerminalOutputZstd, UncompressedLength: uint32(len(data)), Data: payload}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeTerminalOutput(wire); err == nil {
		t.Fatal("dictionary frame accepted")
	}
}

func TestTerminalOutputRejectsOversizedWindowBeforeDecode(t *testing.T) {
	data := bytes.Repeat([]byte("bounded window"), 200)
	encoder, err := zstd.NewWriter(nil, zstd.WithWindowSize(1<<20), zstd.WithSingleSegment(false), zstd.WithEncoderCRC(false))
	if err != nil {
		t.Fatal(err)
	}
	payload := encoder.EncodeAll(data, nil)
	encoder.Close()
	if len(payload) < 6 {
		t.Fatalf("payload too short: %d", len(payload))
	}
	payload[5] = 0x50 // Non-single-segment window descriptor for 1 MiB.
	wire, err := EncodeTerminalOutput(TerminalOutputFrame{Channel: TerminalStdout, StreamID: 1, Encoding: TerminalOutputZstd, UncompressedLength: uint32(len(data)), Data: payload}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InspectTerminalOutput(wire); err == nil {
		t.Fatal("oversized zstd window accepted")
	}
}

func FuzzDecodeTerminalOutput(f *testing.F) {
	raw, _ := EncodeTerminalOutputGated(TerminalOutputFrame{Channel: TerminalStdout, StreamID: 1, Data: []byte("prompt")}, nil, nil)
	compressed, _ := EncodeTerminalOutputGated(TerminalOutputFrame{Channel: TerminalStderr, StreamID: 2, StartSequence: 9, Data: bytes.Repeat([]byte("agent log\r\n"), 400)}, nil, nil)
	for _, seed := range [][]byte{nil, {TerminalOutputOpcode}, raw, compressed, append(append([]byte(nil), compressed...), 0)} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		frame, err := DecodeTerminalOutput(data)
		if err == nil {
			if len(frame.Data) == 0 || len(frame.Data) > MaxBinaryFrame-terminalOutputHeaderLen || frame.StreamID == 0 || uint64(len(frame.Data)) > math.MaxUint64-frame.StartSequence {
				t.Fatalf("invalid successful decode: %#v", frame)
			}
		}
	})
}

func TestTerminalOutputRoundTripsDeterministicSizes(t *testing.T) {
	random := rand.New(rand.NewSource(0x50425054))
	sequence := uint64(0)
	for _, size := range []int{1, 127, 128, 511, 1023, 1024, 4096, 32 << 10, MaxTerminalOutputBytes} {
		data := make([]byte, size)
		if _, err := random.Read(data); err != nil {
			t.Fatal(err)
		}
		channel := TerminalStdout
		if size%2 == 0 {
			channel = TerminalStderr
		}
		wire, err := EncodeTerminalOutputGated(TerminalOutputFrame{Channel: channel, StreamID: 3, StartSequence: sequence, Data: data}, nil, nil)
		if err != nil {
			t.Fatalf("size=%d encode: %v", size, err)
		}
		frame, err := DecodeTerminalOutput(wire)
		if err != nil || frame.Channel != channel || frame.StartSequence != sequence || !bytes.Equal(frame.Data, data) {
			t.Fatalf("size=%d frame=%#v err=%v", size, frame, err)
		}
		sequence += uint64(size)
	}
}

func TestTerminalCodecConcurrentUseAndRepeatedFailures(t *testing.T) {
	data := bytes.Repeat([]byte("concurrent agent output\r\n"), 1300)
	wire, err := EncodeTerminalOutputGated(TerminalOutputFrame{Channel: TerminalStdout, StreamID: 1, Data: data}, nil, nil)
	if err != nil || wire[2] != TerminalOutputZstd {
		t.Fatalf("encoding=%d err=%v", wire[2], err)
	}
	var group sync.WaitGroup
	errorsSeen := make(chan error, 64)
	for worker := 0; worker < 64; worker++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for iteration := 0; iteration < 50; iteration++ {
				frame, decodeErr := DecodeTerminalOutput(wire)
				if decodeErr != nil || !bytes.Equal(frame.Data, data) {
					errorsSeen <- decodeErr
					return
				}
			}
		}()
	}
	done := make(chan struct{})
	go func() { group.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("bounded codec pool deadlocked")
	}
	close(errorsSeen)
	for decodeErr := range errorsSeen {
		t.Fatalf("concurrent decode: %v", decodeErr)
	}
	bad := append([]byte(nil), wire...)
	bad[len(bad)-1] ^= 0xff
	for iteration := 0; iteration < 1000; iteration++ {
		if _, err := DecodeTerminalOutput(bad); err == nil {
			t.Fatal("corrupt frame accepted")
		}
	}
	if len(terminalCodecSlots) != 0 {
		t.Fatalf("codec slots leaked: %d", len(terminalCodecSlots))
	}
}

func BenchmarkTerminalOutputAdaptive32KiB(b *testing.B) {
	frame := TerminalOutputFrame{Channel: TerminalStdout, StreamID: 1, Data: bytes.Repeat([]byte("structured agent log line with ansi \x1b[0m\n"), 800)}
	b.ReportAllocs()
	for range b.N {
		if _, err := EncodeTerminalOutputGated(frame, nil, nil); err != nil {
			b.Fatal(err)
		}
	}
}

func TestTerminalV1FramesRejectMalformedAndOversized(t *testing.T) {
	if _, err := DecodeTerminalInput(make([]byte, terminalInputHeaderLen)); err == nil {
		t.Fatal("truncated input accepted")
	}
	if _, err := EncodeTerminalInput(TerminalInputFrame{StreamID: 1, Sequence: 1, Data: make([]byte, MaxBinaryFrame)}, nil); err == nil {
		t.Fatal("oversized input accepted")
	}
	if _, err := TerminalOpcode([]byte{99}); err == nil {
		t.Fatal("unknown opcode accepted")
	} else {
		var protocolErr *Error
		if !errors.As(err, &protocolErr) || protocolErr.Code != UnsupportedChannel {
			t.Fatalf("unknown opcode error = %v", err)
		}
	}
}

func BenchmarkEncodeTerminalInputOneByte(b *testing.B) {
	frame := TerminalInputFrame{StreamID: 1, Sequence: 1, Data: []byte{'x'}}
	dst := make([]byte, 0, terminalInputHeaderLen+1)
	b.ReportAllocs()
	for range b.N {
		if _, err := EncodeTerminalInput(frame, dst); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEncodeTerminalInput32Bytes(b *testing.B) {
	frame := TerminalInputFrame{StreamID: 1, Sequence: 1, Data: make([]byte, 32)}
	dst := make([]byte, 0, terminalInputHeaderLen+32)
	b.ReportAllocs()
	for range b.N {
		if _, err := EncodeTerminalInput(frame, dst); err != nil {
			b.Fatal(err)
		}
	}
}

// The focus frame a window sends when it becomes the one in use (F3-17) round-trips exactly and rejects anything else.
func TestTerminalActivityFrameRoundTrip(t *testing.T) {
	encoded, err := EncodeTerminalActivity(TerminalActivityFrame{StreamID: 42}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if opcode, err := TerminalOpcode(encoded); err != nil || opcode != TerminalActivityOpcode {
		t.Fatalf("opcode=%d err=%v", opcode, err)
	}
	if frame, err := DecodeTerminalActivity(encoded); err != nil || frame.StreamID != 42 {
		t.Fatalf("decoded=%+v err=%v", frame, err)
	}
	if _, err := EncodeTerminalActivity(TerminalActivityFrame{}, nil); err == nil {
		t.Fatal("stream 0 was encoded")
	}
	if _, err := DecodeTerminalActivity(append(encoded, 0)); err == nil {
		t.Fatal("a frame with a trailing byte was accepted")
	}
}

// Exec stdin compresses like output: a compressible full-size chunk travels as one zstd input frame and decodes to the
// exact bytes; random data stays plain input; a frame whose declared length lies is refused.
func TestTerminalInputAdaptiveCompression(t *testing.T) {
	compressible := bytes.Repeat([]byte("stdin line 0123456789\n"), MaxTerminalInputBytes/22)
	wire, err := EncodeTerminalInputAdaptive(TerminalInputFrame{StreamID: 9, Sequence: 1 << 33, Data: compressible}, nil)
	if err != nil || wire[0] != TerminalInputZstdOpcode || len(wire) >= len(compressible)/10 || len(wire) > MaxBinaryFrame {
		t.Fatalf("compressible input was not sent compressed: err=%v opcode=%d wire=%d", err, wire[0], len(wire))
	}
	frame, err := DecodeTerminalInput(wire)
	if err != nil || frame.StreamID != 9 || frame.Sequence != 1<<33 || !bytes.Equal(frame.Data, compressible) {
		t.Fatalf("compressed input did not decode to its bytes: %v", err)
	}
	random := make([]byte, MaxTerminalInputBytes)
	rand.New(rand.NewSource(1)).Read(random)
	wire, err = EncodeTerminalInputAdaptive(TerminalInputFrame{StreamID: 9, Sequence: 1, Data: random}, nil)
	if err != nil || wire[0] != TerminalInputOpcode || len(wire) != MaxBinaryFrame {
		t.Fatalf("incompressible input was not sent plain: err=%v", err)
	}
	if frame, err = DecodeTerminalInput(wire); err != nil || !bytes.Equal(frame.Data, random) {
		t.Fatalf("plain input did not decode: %v", err)
	}
	if opcode, err := TerminalOpcode([]byte{TerminalInputZstdOpcode}); err != nil || opcode != TerminalInputZstdOpcode {
		t.Fatalf("compressed input opcode refused: %v", err)
	}
	lying, _ := EncodeTerminalInputAdaptive(TerminalInputFrame{StreamID: 9, Sequence: 1, Data: compressible[:4096]}, nil)
	binary.BigEndian.PutUint32(lying[13:17], 4095)
	if _, err := DecodeTerminalInput(lying); err == nil {
		t.Fatal("compressed input with a wrong declared length was accepted")
	}
	binary.BigEndian.PutUint32(lying[13:17], MaxTerminalInputBytes+1)
	if _, err := DecodeTerminalInput(lying); err == nil {
		t.Fatal("compressed input declaring more than a frame was accepted")
	}
}

func TestCompressionGateBacksOffOnIncompressibleOutputAndRecovers(t *testing.T) {
	var gate CompressionGate
	tries := 0
	for range 1000 { // incompressible chunks: every attempt misses
		if gate.attempt() {
			tries++
			gate.record(false)
		}
	}
	if tries > 40 {
		t.Fatalf("%d compression attempts for 1000 incompressible chunks, want the backoff to skip most", tries)
	}
	for range compressionSkipMax + 1 { // the stream turns compressible: found again within one skip window
		if gate.attempt() {
			gate.record(true)
			break
		}
	}
	for i := range 10 {
		if !gate.attempt() {
			t.Fatalf("chunk %d after recovery was not tried", i)
		}
		gate.record(true)
	}
}

func TestGatedEncodingSendsSkippedChunksRawAndStillCompressesTheRest(t *testing.T) {
	random := make([]byte, 64<<10)
	rand.New(rand.NewSource(1)).Read(random)
	zeros := make([]byte, 64<<10)
	var gate CompressionGate
	encoding := func(data []byte) byte {
		wire, err := EncodeTerminalOutputGated(TerminalOutputFrame{Channel: TerminalStdout, StreamID: 1, Data: data}, nil, &gate)
		if err != nil {
			t.Fatal(err)
		}
		return wire[2]
	}
	for range 50 {
		if encoding(random) != TerminalOutputRaw {
			t.Fatal("random chunk was compressed")
		}
	}
	compressed := false
	for range compressionSkipMax + 1 {
		compressed = encoding(zeros) == TerminalOutputZstd
		if compressed {
			break
		}
	}
	if !compressed {
		t.Fatal("compressible output was never compressed again after the backoff")
	}
}

func TestEncodeOutputUsesTheGateAndCountsSkippedChunks(t *testing.T) {
	random := make([]byte, 32<<10)
	rand.New(rand.NewSource(2)).Read(random)
	var gate CompressionGate
	before := TerminalCompressionMetrics()
	for range 100 {
		wire, err := EncodeOutput(&gate, 1, TerminalStdout, 0, random)
		if err != nil || wire[2] != TerminalOutputRaw {
			t.Fatalf("random chunk: %v encoding %d", err, wire[2])
		}
	}
	after := TerminalCompressionMetrics()
	if skipped := after.SkippedFrames - before.SkippedFrames; skipped < 60 {
		t.Fatalf("only %d of 100 incompressible chunks skipped the attempt", skipped)
	}
	if tried := after.InsufficientFrames - before.InsufficientFrames; tried > 40 {
		t.Fatalf("%d attempts for 100 incompressible chunks", tried)
	}
	before = TerminalCompressionMetrics()
	for range 20 { // no gate: every chunk is tried
		if _, err := EncodeOutput(nil, 1, TerminalStdout, 0, random); err != nil {
			t.Fatal(err)
		}
	}
	after = TerminalCompressionMetrics()
	if after.SkippedFrames != before.SkippedFrames || after.InsufficientFrames-before.InsufficientFrames != 20 {
		t.Fatalf("a nil gate skipped: %+v -> %+v", before, after)
	}
}
