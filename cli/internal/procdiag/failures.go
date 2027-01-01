package procdiag

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"sync/atomic"
)

// maximumFailureBytes bounds the events of one answer before compression.
const maximumFailureBytes = 512 << 10

var failureSource atomic.Pointer[func(context.Context) ([]byte, error)]

// SetFailureSource names where this process reads its recorded failures, newest last.
func SetFailureSource(source func(context.Context) ([]byte, error)) { failureSource.Store(&source) }

// localFailures is the newest whole records that fit one answer.
func localFailures() (Answer, error) {
	source := failureSource.Load()
	if source == nil {
		return Answer{}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), peerCallTimeout)
	defer cancel()
	data, err := (*source)(ctx)
	if err != nil {
		return Answer{}, err
	}
	for limit := maximumFailureBytes; ; limit /= 2 {
		if len(data) > limit {
			data = data[len(data)-limit:]
			data = data[bytes.IndexByte(data, '\n')+1:]
		}
		if len(data) == 0 {
			return Answer{}, nil
		}
		var packed bytes.Buffer
		writer := gzip.NewWriter(&packed)
		if _, err := writer.Write(data); err != nil {
			return Answer{}, err
		}
		if err := writer.Close(); err != nil {
			return Answer{}, err
		}
		if packed.Len() <= MaximumPackedBytes {
			return Answer{Data: packed.Bytes()}, nil
		}
	}
}

// GatherFailures asks hostd, whose log also holds the machine guard's, for its recorded failures. The bundle checks
// each record before it takes it.
func GatherFailures(ctx context.Context, peer Peer) []byte {
	if peer == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, peerCallTimeout)
	defer cancel()
	answer, err := peer(ctx, ProcessHostd, ItemFailures)
	if err != nil || !answer.Valid() || len(answer.Data) == 0 {
		return nil
	}
	reader, err := gzip.NewReader(bytes.NewReader(answer.Data))
	if err != nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(reader, maximumFailureBytes))
	if err != nil {
		return nil
	}
	return data
}
