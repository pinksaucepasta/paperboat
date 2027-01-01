package protocol

import (
	"encoding/binary"
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/klauspost/compress/zstd"
)

var terminalEncoderPool sync.Pool
var terminalDecoderPool sync.Pool
var terminalCodecSlots = make(chan struct{}, 16)

type compressionCounters struct {
	smallFrames, insufficientFrames, compressedFrames, skippedFrames atomic.Uint64
	rawBytes, encodedBytes                                           atomic.Uint64
	encodeFailures, decodeFailures                                   atomic.Uint64
	encodeNanos, decodeNanos                                         atomic.Uint64
}

type CompressionMetrics struct {
	SmallFrames        uint64
	InsufficientFrames uint64
	CompressedFrames   uint64
	SkippedFrames      uint64 // sent raw without an attempt: the stream's CompressionGate was backing off
	RawBytes           uint64
	EncodedBytes       uint64
	EncodeFailures     uint64
	DecodeFailures     uint64
	EncodeNanos        uint64
	DecodeNanos        uint64
}

var terminalCompressionCounters compressionCounters

func TerminalCompressionMetrics() CompressionMetrics {
	return CompressionMetrics{
		SmallFrames:        terminalCompressionCounters.smallFrames.Load(),
		InsufficientFrames: terminalCompressionCounters.insufficientFrames.Load(),
		CompressedFrames:   terminalCompressionCounters.compressedFrames.Load(),
		SkippedFrames:      terminalCompressionCounters.skippedFrames.Load(),
		RawBytes:           terminalCompressionCounters.rawBytes.Load(),
		EncodedBytes:       terminalCompressionCounters.encodedBytes.Load(),
		EncodeFailures:     terminalCompressionCounters.encodeFailures.Load(),
		DecodeFailures:     terminalCompressionCounters.decodeFailures.Load(),
		EncodeNanos:        terminalCompressionCounters.encodeNanos.Load(),
		DecodeNanos:        terminalCompressionCounters.decodeNanos.Load(),
	}
}

// Terminal v1 uses one WebSocket binary message per frame. WebSocket message
// boundaries provide framing, so terminal frames do not carry another length.
const (
	TerminalInputOpcode byte = iota + 1
	TerminalOutputOpcode
	TerminalACKOpcode
	TerminalResizeOpcode
	TerminalEOFOpcode
	// TerminalActivityOpcode says the sending window is in use (it was clicked); the PTY size follows the window that
	// was last active. Typing says the same without a frame.
	TerminalActivityOpcode
	// TerminalInputZstdOpcode is input whose data is one zstd frame: the input header, then the uncompressed length
	// (uint32). Exec stdin uses it when compression pays, like output (EncodeTerminalInputAdaptive).
	TerminalInputZstdOpcode
	// TerminalVisibleOpcode says whether the sending window is on screen: what a program finished counts as seen there.
	TerminalVisibleOpcode
	// TerminalOpcodeEnd stays last: a new opcode goes above it and is then accepted.
	TerminalOpcodeEnd
)

const (
	TerminalStdout byte = 1
	TerminalStderr byte = 2
	// Output channel 3 carries a browser screen checkpoint before live PTY
	// output. It is never part of the PTY output sequence or ACK cursor.
	TerminalScreenCheckpoint byte = 3
	// Bits of a checkpoint frame's first byte. CheckpointReplay: no screen; the output frames before it replayed
	// what a resuming browser missed, up to this boundary. CheckpointGap: a resume whose output is gone; a screen.
	CheckpointFinal  byte = 1
	CheckpointReplay byte = 2
	CheckpointGap    byte = 4
	// Channel 4 delivers a broadcast epoch key inside authenticated inner TLS.
	// It does not advance the PTY output cursor.
	TerminalBroadcastKey byte = 4

	terminalInputHeaderLen                = 13
	terminalInputZstdHeaderLen            = 17
	MaxTerminalInputBytes                 = MaxBinaryFrame - terminalInputHeaderLen
	terminalOutputHeaderLen               = 19
	TerminalOutputHeaderBytes             = terminalOutputHeaderLen
	TerminalOutputRaw                byte = 0
	TerminalOutputZstd               byte = 1
	TerminalOutputMinCompress             = 1024
	TerminalOutputMinSavingsBytes         = 32
	TerminalOutputMinSavingsPercent       = 5
	MaxTerminalOutputBytes                = MaxBinaryFrame - terminalOutputHeaderLen
	MaxTerminalScreenCheckpointBytes      = 4 << 20
	terminalACKLen                        = 13
	terminalResizeLen                     = 17
	terminalEOFLen                        = 13
	terminalActivityLen                   = 5
	terminalVisibleLen                    = terminalActivityLen + 1
)

type TerminalInputFrame struct {
	StreamID uint32
	Sequence uint64
	Data     []byte
}

type TerminalOutputFrame struct {
	Channel            byte
	StreamID           uint32
	StartSequence      uint64
	Encoding           byte
	UncompressedLength uint32
	Data               []byte
}

type TerminalOutputInfo struct {
	Encoding           byte
	StreamID           uint32
	StartSequence      uint64
	UncompressedLength uint32
}

func InspectTerminalOutput(message []byte) (TerminalOutputInfo, error) {
	if len(message) <= terminalOutputHeaderLen || len(message) > MaxBinaryFrame || message[0] != TerminalOutputOpcode || (message[1] != TerminalStdout && message[1] != TerminalStderr && message[1] != TerminalScreenCheckpoint && message[1] != TerminalBroadcastKey) || (message[2] != TerminalOutputRaw && message[2] != TerminalOutputZstd) {
		return TerminalOutputInfo{}, &Error{Code: InvalidFrame}
	}
	info := TerminalOutputInfo{Encoding: message[2], StreamID: binary.BigEndian.Uint32(message[3:7]), StartSequence: binary.BigEndian.Uint64(message[7:15]), UncompressedLength: binary.BigEndian.Uint32(message[15:19])}
	if info.StreamID == 0 || info.UncompressedLength == 0 || info.UncompressedLength > MaxBinaryFrame-terminalOutputHeaderLen || uint64(info.UncompressedLength) > math.MaxUint64-info.StartSequence {
		return TerminalOutputInfo{}, &Error{Code: InvalidFrame}
	}
	payload := message[terminalOutputHeaderLen:]
	if info.Encoding == TerminalOutputRaw {
		if len(payload) != int(info.UncompressedLength) {
			return TerminalOutputInfo{}, &Error{Code: InvalidFrame}
		}
		return info, nil
	}
	var header zstd.Header
	if err := header.Decode(payload); err != nil || header.Skippable || header.DictionaryID != 0 || !header.HasFCS || header.FrameContentSize != uint64(info.UncompressedLength) || !header.SingleSegment && header.WindowSize > MaxTerminalOutputBytes {
		return TerminalOutputInfo{}, &Error{Code: InvalidFrame, Cause: errors.New("invalid zstd frame header")}
	}
	if size, err := zstdFrameSize(payload, header); err != nil || size != len(payload) {
		return TerminalOutputInfo{}, &Error{Code: InvalidFrame, Cause: errors.New("zstd payload must contain exactly one frame")}
	}
	return info, nil
}

type TerminalACKFrame struct {
	StreamID     uint32
	NextSequence uint64
}

type TerminalResizeFrame struct {
	StreamID uint32
	Columns  uint16
	Rows     uint16
	Sequence uint64
}

type TerminalActivityFrame struct{ StreamID uint32 }

type TerminalVisibleFrame struct {
	StreamID uint32
	Visible  bool
}

type TerminalEOFFrame struct {
	StreamID uint32
	Sequence uint64
}

func EncodeTerminalInput(frame TerminalInputFrame, dst []byte) ([]byte, error) {
	if frame.StreamID == 0 || frame.Sequence == 0 || len(frame.Data) == 0 || len(frame.Data) > MaxBinaryFrame-terminalInputHeaderLen {
		return nil, &Error{Code: InvalidFrame}
	}
	dst = growFrame(dst, terminalInputHeaderLen+len(frame.Data))
	dst[0] = TerminalInputOpcode
	binary.BigEndian.PutUint32(dst[1:5], frame.StreamID)
	binary.BigEndian.PutUint64(dst[5:13], frame.Sequence)
	copy(dst[13:], frame.Data)
	return dst, nil
}

func DecodeTerminalInput(message []byte) (TerminalInputFrame, error) {
	if len(message) > 0 && message[0] == TerminalInputZstdOpcode {
		return decodeTerminalInputZstd(message)
	}
	if len(message) <= terminalInputHeaderLen || len(message) > MaxBinaryFrame || message[0] != TerminalInputOpcode {
		return TerminalInputFrame{}, &Error{Code: InvalidFrame}
	}
	frame := TerminalInputFrame{StreamID: binary.BigEndian.Uint32(message[1:5]), Sequence: binary.BigEndian.Uint64(message[5:13]), Data: message[13:]}
	if frame.StreamID == 0 || frame.Sequence == 0 {
		return TerminalInputFrame{}, &Error{Code: InvalidFrame}
	}
	return frame, nil
}

func decodeTerminalInputZstd(message []byte) (TerminalInputFrame, error) {
	if len(message) <= terminalInputZstdHeaderLen || len(message) > MaxBinaryFrame || message[0] != TerminalInputZstdOpcode {
		return TerminalInputFrame{}, &Error{Code: InvalidFrame}
	}
	frame := TerminalInputFrame{StreamID: binary.BigEndian.Uint32(message[1:5]), Sequence: binary.BigEndian.Uint64(message[5:13])}
	declared := binary.BigEndian.Uint32(message[13:17])
	if frame.StreamID == 0 || frame.Sequence == 0 || declared == 0 || declared > MaxTerminalInputBytes {
		return TerminalInputFrame{}, &Error{Code: InvalidFrame}
	}
	data, err := zstdDecode(message[17:], int(declared))
	if err != nil {
		return TerminalInputFrame{}, &Error{Code: InvalidFrame, Cause: err}
	}
	frame.Data = data
	return frame, nil
}

// EncodeTerminalInputAdaptive sends data zstd-compressed (TerminalInputZstdOpcode) when that saves as much as output
// compression requires, else as plain input. Data is at most MaxTerminalInputBytes.
func EncodeTerminalInputAdaptive(frame TerminalInputFrame, dst []byte) ([]byte, error) {
	compressed, err := compressTerminal(frame.Data)
	if err != nil {
		return nil, err
	}
	if compressed == nil || frame.StreamID == 0 || frame.Sequence == 0 || len(frame.Data) > MaxTerminalInputBytes {
		return EncodeTerminalInput(frame, dst)
	}
	dst = growFrame(dst, terminalInputZstdHeaderLen+len(compressed))
	dst[0] = TerminalInputZstdOpcode
	binary.BigEndian.PutUint32(dst[1:5], frame.StreamID)
	binary.BigEndian.PutUint64(dst[5:13], frame.Sequence)
	binary.BigEndian.PutUint32(dst[13:17], uint32(len(frame.Data)))
	copy(dst[17:], compressed)
	return dst, nil
}

// compressTerminal returns data as one zstd frame when that saves TerminalOutputMinSavingsBytes and
// TerminalOutputMinSavingsPercent, or nil when data is small or does not compress enough.
func compressTerminal(data []byte) ([]byte, error) {
	if len(data) < TerminalOutputMinCompress {
		return nil, nil
	}
	terminalCodecSlots <- struct{}{}
	defer func() { <-terminalCodecSlots }()
	enc, err := takeTerminalEncoder()
	if err != nil {
		return nil, err
	}
	compressed := enc.EncodeAll(data, nil)
	terminalEncoderPool.Put(enc)
	if len(compressed)+TerminalOutputMinSavingsBytes <= len(data) && len(compressed)*100 <= len(data)*(100-TerminalOutputMinSavingsPercent) {
		return compressed, nil
	}
	return nil, nil
}

func EncodeTerminalOutput(frame TerminalOutputFrame, dst []byte) ([]byte, error) {
	declared := frame.UncompressedLength
	if declared == 0 && frame.Encoding == TerminalOutputRaw {
		declared = uint32(len(frame.Data))
	}
	if (frame.Channel != TerminalStdout && frame.Channel != TerminalStderr && frame.Channel != TerminalScreenCheckpoint && frame.Channel != TerminalBroadcastKey) || frame.StreamID == 0 || len(frame.Data) == 0 || len(frame.Data) > MaxBinaryFrame-terminalOutputHeaderLen || declared == 0 || declared > MaxBinaryFrame-terminalOutputHeaderLen || uint64(declared) > math.MaxUint64-frame.StartSequence {
		return nil, &Error{Code: InvalidFrame}
	}
	if frame.Encoding != TerminalOutputRaw && frame.Encoding != TerminalOutputZstd {
		return nil, &Error{Code: InvalidFrame}
	}
	if frame.Encoding == TerminalOutputRaw && int(declared) != len(frame.Data) {
		return nil, &Error{Code: InvalidFrame}
	}
	dst = growFrame(dst, terminalOutputHeaderLen+len(frame.Data))
	dst[0], dst[1], dst[2] = TerminalOutputOpcode, frame.Channel, frame.Encoding
	binary.BigEndian.PutUint32(dst[3:7], frame.StreamID)
	binary.BigEndian.PutUint64(dst[7:15], frame.StartSequence)
	binary.BigEndian.PutUint32(dst[15:19], declared)
	copy(dst[19:], frame.Data)
	return dst, nil
}

func DecodeTerminalOutput(message []byte) (TerminalOutputFrame, error) {
	info, err := InspectTerminalOutput(message)
	if err != nil {
		terminalCompressionCounters.decodeFailures.Add(1)
		return TerminalOutputFrame{}, err
	}
	declared := int(info.UncompressedLength)
	var decoded []byte
	if info.Encoding == TerminalOutputRaw {
		decoded = message[19:]
	} else {
		started := time.Now()
		decoded, err = zstdDecode(message[19:], declared)
		terminalCompressionCounters.decodeNanos.Add(uint64(time.Since(started).Nanoseconds()))
		if err != nil {
			terminalCompressionCounters.decodeFailures.Add(1)
			return TerminalOutputFrame{}, &Error{Code: InvalidFrame, Cause: err}
		}
	}
	frame := TerminalOutputFrame{Channel: message[1], Encoding: info.Encoding, UncompressedLength: info.UncompressedLength, StreamID: info.StreamID, StartSequence: info.StartSequence, Data: decoded}
	if len(decoded) != declared {
		return TerminalOutputFrame{}, &Error{Code: InvalidFrame}
	}
	return frame, nil
}

// CompressionGate backs compression off for a stream whose chunks stop compressing, like ssh and rsync do: after
// compressionMisses chunks in a row that saved too little, it skips the next compressionSkip chunks, doubling the skip
// (up to compressionSkipMax) at every further miss, and one chunk that compresses restores trying every chunk. Bulk
// incompressible output (a file, a stream of random bytes) then pays one attempt per ~64 chunks instead of one each.
type CompressionGate struct {
	mu     sync.Mutex
	misses int
	skip   int // chunks still to pass without an attempt
	next   int // the skip the next miss sets
}

const (
	compressionMisses  = 2
	compressionSkipMin = 2
	compressionSkipMax = 64
)

// attempt reports whether the next chunk should be tried for compression.
func (g *CompressionGate) attempt() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.skip > 0 {
		g.skip--
		return false
	}
	return true
}

func (g *CompressionGate) record(compressed bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if compressed {
		g.misses, g.next = 0, 0
		return
	}
	if g.misses++; g.misses >= compressionMisses {
		g.next = min(max(g.next*2, compressionSkipMin), compressionSkipMax)
		g.skip = g.next
	}
}

// EncodeOutput is the one way a connection or publisher encodes a chunk of terminal or exec output: adaptive zstd under
// the stream's CompressionGate (nil tries every chunk).
func EncodeOutput(gate *CompressionGate, streamID uint32, channel byte, startSequence uint64, data []byte) ([]byte, error) {
	return EncodeTerminalOutputGated(TerminalOutputFrame{Channel: channel, StreamID: streamID, StartSequence: startSequence, Data: data}, nil, gate)
}

// EncodeTerminalOutputGated encodes a frame, compressing only when the stream's CompressionGate allows (nil tries
// every chunk).
func EncodeTerminalOutputGated(frame TerminalOutputFrame, dst []byte, gate *CompressionGate) ([]byte, error) {
	started := time.Now()
	frame.Encoding = TerminalOutputRaw
	frame.UncompressedLength = uint32(len(frame.Data))
	decision := &terminalCompressionCounters.smallFrames
	if len(frame.Data) >= TerminalOutputMinCompress {
		decision = &terminalCompressionCounters.skippedFrames
		if gate == nil || gate.attempt() {
			decision = &terminalCompressionCounters.insufficientFrames
			compressed, err := compressTerminal(frame.Data)
			if err != nil {
				terminalCompressionCounters.encodeFailures.Add(1)
				return nil, &Error{Code: InvalidFrame, Cause: err}
			}
			if gate != nil {
				gate.record(compressed != nil)
			}
			if compressed != nil {
				frame.Encoding, frame.Data = TerminalOutputZstd, compressed
				decision = &terminalCompressionCounters.compressedFrames
			}
		}
	}
	wire, err := EncodeTerminalOutput(frame, dst)
	terminalCompressionCounters.encodeNanos.Add(uint64(time.Since(started).Nanoseconds()))
	if err != nil {
		terminalCompressionCounters.encodeFailures.Add(1)
		return nil, err
	}
	terminalCompressionCounters.encodedBytes.Add(uint64(len(wire) - terminalOutputHeaderLen))
	terminalCompressionCounters.rawBytes.Add(uint64(frame.UncompressedLength))
	decision.Add(1)
	return wire, nil
}

func zstdDecode(payload []byte, declared int) ([]byte, error) {
	var header zstd.Header
	if err := header.Decode(payload); err != nil || header.Skippable || header.DictionaryID != 0 || !header.HasFCS || header.FrameContentSize != uint64(declared) || !header.SingleSegment && header.WindowSize > MaxTerminalOutputBytes {
		return nil, errors.New("invalid zstd frame header")
	}
	if size, err := zstdFrameSize(payload, header); err != nil || size != len(payload) {
		return nil, errors.New("zstd payload must contain exactly one frame")
	}
	terminalCodecSlots <- struct{}{}
	defer func() { <-terminalCodecSlots }()
	dec, err := takeTerminalDecoder()
	if err != nil {
		return nil, err
	}
	defer terminalDecoderPool.Put(dec)
	out, err := dec.DecodeAll(payload, make([]byte, 0, declared))
	if err != nil || len(out) != declared {
		return nil, errors.New("invalid zstd output")
	}
	return out, nil
}

func takeTerminalEncoder() (*zstd.Encoder, error) {
	if pooled := terminalEncoderPool.Get(); pooled != nil {
		return pooled.(*zstd.Encoder), nil
	}
	return zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderCRC(false), zstd.WithEncoderConcurrency(1))
}

func takeTerminalDecoder() (*zstd.Decoder, error) {
	if pooled := terminalDecoderPool.Get(); pooled != nil {
		return pooled.(*zstd.Decoder), nil
	}
	return zstd.NewReader(nil, zstd.WithDecoderMaxMemory(uint64(MaxBinaryFrame)*4), zstd.WithDecoderMaxWindow(uint64(MaxBinaryFrame)), zstd.WithDecoderConcurrency(1))
}

func zstdFrameSize(payload []byte, header zstd.Header) (int, error) {
	offset := header.HeaderSize
	for {
		if len(payload)-offset < 3 {
			return 0, errors.New("truncated zstd block header")
		}
		block := uint32(payload[offset]) | uint32(payload[offset+1])<<8 | uint32(payload[offset+2])<<16
		offset += 3
		last := block&1 != 0
		blockType := (block >> 1) & 3
		blockSize := int(block >> 3)
		if blockType == 3 {
			return 0, errors.New("reserved zstd block type")
		}
		payloadSize := blockSize
		if blockType == 1 {
			payloadSize = 1
		}
		if payloadSize < 0 || payloadSize > len(payload)-offset {
			return 0, errors.New("truncated zstd block")
		}
		offset += payloadSize
		if last {
			if header.HasCheckSum {
				if len(payload)-offset < 4 {
					return 0, errors.New("truncated zstd checksum")
				}
				offset += 4
			}
			return offset, nil
		}
	}
}

func EncodeTerminalACK(frame TerminalACKFrame, dst []byte) ([]byte, error) {
	if frame.StreamID == 0 {
		return nil, &Error{Code: InvalidFrame}
	}
	dst = growFrame(dst, terminalACKLen)
	dst[0] = TerminalACKOpcode
	binary.BigEndian.PutUint32(dst[1:5], frame.StreamID)
	binary.BigEndian.PutUint64(dst[5:13], frame.NextSequence)
	return dst, nil
}

func DecodeTerminalACK(message []byte) (TerminalACKFrame, error) {
	if len(message) != terminalACKLen || message[0] != TerminalACKOpcode {
		return TerminalACKFrame{}, &Error{Code: InvalidFrame}
	}
	frame := TerminalACKFrame{StreamID: binary.BigEndian.Uint32(message[1:5]), NextSequence: binary.BigEndian.Uint64(message[5:13])}
	if frame.StreamID == 0 {
		return TerminalACKFrame{}, &Error{Code: InvalidFrame}
	}
	return frame, nil
}

func EncodeTerminalResize(frame TerminalResizeFrame, dst []byte) ([]byte, error) {
	if frame.StreamID == 0 || frame.Columns == 0 || frame.Rows == 0 || frame.Sequence == 0 {
		return nil, &Error{Code: InvalidFrame}
	}
	dst = growFrame(dst, terminalResizeLen)
	dst[0] = TerminalResizeOpcode
	binary.BigEndian.PutUint32(dst[1:5], frame.StreamID)
	binary.BigEndian.PutUint16(dst[5:7], frame.Columns)
	binary.BigEndian.PutUint16(dst[7:9], frame.Rows)
	binary.BigEndian.PutUint64(dst[9:17], frame.Sequence)
	return dst, nil
}

func EncodeTerminalActivity(frame TerminalActivityFrame, dst []byte) ([]byte, error) {
	if frame.StreamID == 0 {
		return nil, &Error{Code: InvalidFrame}
	}
	dst = growFrame(dst, terminalActivityLen)
	dst[0] = TerminalActivityOpcode
	binary.BigEndian.PutUint32(dst[1:5], frame.StreamID)
	return dst, nil
}

func DecodeTerminalActivity(message []byte) (TerminalActivityFrame, error) {
	if len(message) != terminalActivityLen || message[0] != TerminalActivityOpcode {
		return TerminalActivityFrame{}, &Error{Code: InvalidFrame}
	}
	frame := TerminalActivityFrame{StreamID: binary.BigEndian.Uint32(message[1:5])}
	if frame.StreamID == 0 {
		return TerminalActivityFrame{}, &Error{Code: InvalidFrame}
	}
	return frame, nil
}

func EncodeTerminalVisible(frame TerminalVisibleFrame, dst []byte) ([]byte, error) {
	if frame.StreamID == 0 {
		return nil, &Error{Code: InvalidFrame}
	}
	dst = growFrame(dst, terminalVisibleLen)
	dst[0], dst[5] = TerminalVisibleOpcode, 0
	binary.BigEndian.PutUint32(dst[1:5], frame.StreamID)
	if frame.Visible {
		dst[5] = 1
	}
	return dst, nil
}

func DecodeTerminalVisible(message []byte) (TerminalVisibleFrame, error) {
	if len(message) != terminalVisibleLen || message[0] != TerminalVisibleOpcode || message[5] > 1 {
		return TerminalVisibleFrame{}, &Error{Code: InvalidFrame}
	}
	frame := TerminalVisibleFrame{StreamID: binary.BigEndian.Uint32(message[1:5]), Visible: message[5] == 1}
	if frame.StreamID == 0 {
		return TerminalVisibleFrame{}, &Error{Code: InvalidFrame}
	}
	return frame, nil
}

func DecodeTerminalResize(message []byte) (TerminalResizeFrame, error) {
	if len(message) != terminalResizeLen || message[0] != TerminalResizeOpcode {
		return TerminalResizeFrame{}, &Error{Code: InvalidFrame}
	}
	frame := TerminalResizeFrame{StreamID: binary.BigEndian.Uint32(message[1:5]), Columns: binary.BigEndian.Uint16(message[5:7]), Rows: binary.BigEndian.Uint16(message[7:9]), Sequence: binary.BigEndian.Uint64(message[9:17])}
	if frame.StreamID == 0 || frame.Columns == 0 || frame.Rows == 0 || frame.Sequence == 0 {
		return TerminalResizeFrame{}, &Error{Code: InvalidFrame}
	}
	return frame, nil
}

func EncodeTerminalEOF(frame TerminalEOFFrame, dst []byte) ([]byte, error) {
	if frame.StreamID == 0 || frame.Sequence == 0 {
		return nil, &Error{Code: InvalidFrame}
	}
	dst = growFrame(dst, terminalEOFLen)
	dst[0] = TerminalEOFOpcode
	binary.BigEndian.PutUint32(dst[1:5], frame.StreamID)
	binary.BigEndian.PutUint64(dst[5:13], frame.Sequence)
	return dst, nil
}

func DecodeTerminalEOF(message []byte) (TerminalEOFFrame, error) {
	if len(message) != terminalEOFLen || message[0] != TerminalEOFOpcode {
		return TerminalEOFFrame{}, &Error{Code: InvalidFrame}
	}
	frame := TerminalEOFFrame{StreamID: binary.BigEndian.Uint32(message[1:5]), Sequence: binary.BigEndian.Uint64(message[5:13])}
	if frame.StreamID == 0 || frame.Sequence == 0 {
		return TerminalEOFFrame{}, &Error{Code: InvalidFrame}
	}
	return frame, nil
}

func TerminalOpcode(message []byte) (byte, error) {
	if len(message) == 0 {
		return 0, &Error{Code: InvalidFrame, Cause: errors.New("terminal frame is empty")}
	}
	if message[0] < TerminalInputOpcode || message[0] >= TerminalOpcodeEnd {
		return 0, &Error{Code: UnsupportedChannel}
	}
	return message[0], nil
}

func growFrame(dst []byte, size int) []byte {
	if cap(dst) < size {
		return make([]byte, size)
	}
	return dst[:size]
}
