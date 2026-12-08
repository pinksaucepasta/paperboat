// Package resume keeps an upgraded (101) carrier stream alive across the death
// of the carrier stream under it. Both ends wrap the stream after the 101 and
// exchange length-prefixed frames: application data, cumulative acks, a start
// offset after a reattach, and FIN/CLOSE. Each side keeps the bytes it wrote
// that the peer has not acknowledged, so a replacement stream can continue
// exactly where the peer stopped receiving. Offsets count application bytes
// only, never frame headers.
package resume

import (
	"encoding/binary"
	"errors"
	"io"
)

// Frame types. Every frame starts with one type byte.
const (
	FrameData  byte = 1 // u32 length, then 1..MaxFrameData application bytes
	FrameAck   byte = 2 // u64 cumulative count of application bytes received
	FrameStart byte = 3 // u64 offset of the first data byte on this stream (first frame after a reattach)
	FrameFIN   byte = 4 // sender will write no more application bytes (half close)
	FrameClose byte = 5 // sender closed its side entirely; a later stream error is terminal
)

// MaxFrameData bounds one data frame's payload. Readers reject larger lengths
// before allocating.
const MaxFrameData = 16 << 10

const dataHeader = 1 + 4

var (
	ErrFrameTooLarge = errors.New("resume: frame too large")
	ErrBadFrame      = errors.New("resume: malformed frame")
)

// Frame is one decoded frame. Data aliases the caller's buffer.
type Frame struct {
	Type   byte
	Offset uint64 // FrameAck, FrameStart
	Data   []byte // FrameData
}

// ReadFrame decodes one frame from r into buf (which must hold MaxFrameData
// bytes). A data length of zero or above MaxFrameData is rejected.
func ReadFrame(r io.Reader, buf []byte) (Frame, error) {
	if len(buf) < MaxFrameData {
		return Frame{}, ErrBadFrame
	}
	var head [9]byte
	if _, err := io.ReadFull(r, head[:1]); err != nil {
		return Frame{}, err
	}
	switch head[0] {
	case FrameData:
		if _, err := io.ReadFull(r, head[1:5]); err != nil {
			return Frame{}, unexpected(err)
		}
		n := binary.BigEndian.Uint32(head[1:5])
		if n == 0 {
			return Frame{}, ErrBadFrame
		}
		if n > MaxFrameData {
			return Frame{}, ErrFrameTooLarge
		}
		if _, err := io.ReadFull(r, buf[:n]); err != nil {
			return Frame{}, unexpected(err)
		}
		return Frame{Type: FrameData, Data: buf[:n]}, nil
	case FrameAck, FrameStart:
		if _, err := io.ReadFull(r, head[1:9]); err != nil {
			return Frame{}, unexpected(err)
		}
		return Frame{Type: head[0], Offset: binary.BigEndian.Uint64(head[1:9])}, nil
	case FrameFIN, FrameClose:
		return Frame{Type: head[0]}, nil
	default:
		return Frame{}, ErrBadFrame
	}
}

func unexpected(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

func appendDataFrames(dst, data []byte) []byte {
	for len(data) > 0 {
		n := min(len(data), MaxFrameData)
		dst = append(dst, FrameData, 0, 0, 0, 0)
		binary.BigEndian.PutUint32(dst[len(dst)-4:], uint32(n))
		dst = append(dst, data[:n]...)
		data = data[n:]
	}
	return dst
}

func appendOffsetFrame(dst []byte, typ byte, off uint64) []byte {
	dst = append(dst, typ, 0, 0, 0, 0, 0, 0, 0, 0)
	binary.BigEndian.PutUint64(dst[len(dst)-8:], off)
	return dst
}
