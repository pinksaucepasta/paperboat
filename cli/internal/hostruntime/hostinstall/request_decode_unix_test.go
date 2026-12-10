//go:build linux || darwin

package hostinstall

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// decodeTestRequest is a request DecodeServiceRequest accepts on this platform.
func decodeTestRequest() string {
	source := `{"version":"2026.12.9","platform":"` + runtime.GOOS + `","architecture":"` + runtime.GOARCH + `","distribution":"custom","sha256":"` + strings.Repeat("ab", 32) + `","length":10}`
	return `{"executable":"/tmp/pb","control_url":"https://pprbt.example","source":` + source + `}`
}

// The root step's request: a read or parse failure keeps its typed cause without formatting it (its text may hold
// the request's bytes), and the size bound counts every byte, whitespace included.
func TestDecodePreservesFailureAndEnforcesCompleteRequestBound(t *testing.T) {
	t.Run("read cause", func(t *testing.T) {
		formatted := 0
		_, err := DecodeServiceRequest(io.MultiReader(strings.NewReader(`{"executable":`), failedDecodeReader{formatted: &formatted}))
		if !errors.Is(err, syscall.EIO) || !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("read cause lost: %T", err)
		}
		if formatted != 0 || strings.Contains(err.Error(), "PRIVATE") {
			t.Fatal("reader content exposed")
		}
	})
	t.Run("typed parser", func(t *testing.T) {
		_, err := DecodeServiceRequest(strings.NewReader(`{"executable":123}`))
		var typed *json.UnmarshalTypeError
		if !errors.As(err, &typed) || !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("parser cause lost: %T", err)
		}
	})
	t.Run("all bytes bounded", func(t *testing.T) {
		payload := append([]byte(decodeTestRequest()), bytes.Repeat([]byte(" "), MaxServiceRequest)...)
		if _, err := DecodeServiceRequest(bytes.NewReader(payload)); !errors.Is(err, ErrInvalidRequest) {
			t.Fatal("oversized request accepted")
		}
		if _, err := DecodeServiceRequest(strings.NewReader(decodeTestRequest())); err != nil {
			t.Fatalf("fresh valid request did not recover: %v", err)
		}
	})
}

// Exactly one request with known fields: an unknown field (a login user, a command) or anything after the request
// is refused, so the root step never acts on input the caller's checks did not see.
func TestDecodeRejectsUnknownAndTrailingFields(t *testing.T) {
	good := decodeTestRequest()
	if _, err := DecodeServiceRequest(strings.NewReader(good + " \n")); err != nil {
		t.Fatalf("trailing whitespace refused: %v", err)
	}
	for _, input := range []string{
		strings.Replace(good, `"executable":`, `"command":"sh","executable":`, 1),
		good + ` {}`,
		good + `}`,
		good + `]`,
		good + `x`,
	} {
		if _, err := DecodeServiceRequest(strings.NewReader(input)); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("input accepted: %s: %v", input, err)
		}
	}
}

type failedDecodeReader struct{ formatted *int }

func (r failedDecodeReader) Read([]byte) (int, error) { return 0, privateDecodeReadFailure(r) }

type privateDecodeReadFailure struct{ formatted *int }

func (e privateDecodeReadFailure) Error() string { *e.formatted++; return "PRIVATE reader data" }
func (e privateDecodeReadFailure) Unwrap() error { return syscall.EIO }
