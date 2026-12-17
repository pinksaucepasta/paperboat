package tunnel

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"

	"github.com/quic-go/quic-go"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// pipelinedExec sends hello and starts an exec over a pipelined welcome; first answers in place of the welcome.
// It checks hello and the start request both leave before anything is read, and returns initialize's error.
func pipelinedExec(t *testing.T, first func(helloID string) execMessage, thenResponse bool) error {
	t.Helper()
	message := newExecMessageConnection()
	helloID, err := writeNativeHello(t.Context(), message)
	if err != nil {
		t.Fatal(err)
	}
	request := ExecRequest{OperationID: "operation_exec_1", Argv: []string{"/bin/true"}}
	exec := &helperExecConn{message: &pipelinedWelcome{helperMessageConnection: message, helloID: helloID}, target: &resolver.TerminalTarget{}, request: request, events: make(chan ExecEvent, 4), done: make(chan struct{}), pending: make(map[string]chan helperFrame)}
	go func() {
		var hello, start helperFrame
		_ = json.Unmarshal((<-message.writes).data, &hello)
		_ = json.Unmarshal((<-message.writes).data, &start) // sent before any answer: one flight
		if hello.Type != "hello" || start.Type != "request" || start.Capability != "exec.v1" {
			message.reads <- execMessage{err: errors.New("frames out of order")}
			return
		}
		message.reads <- first(helloID)
		if thenResponse {
			payload, _ := json.Marshal(map[string]any{"result": map[string]any{"stream_id": 1, "snapshot": map[string]any{"operation_id": request.OperationID, "state": "running"}}})
			response, _ := json.Marshal(helperFrame{Type: "response", RequestID: start.RequestID, Version: helperProtocolVersion, OperationID: request.OperationID, Payload: payload})
			message.reads <- execMessage{kind: helperStructuredMessage, data: response}
		}
	}()
	err = exec.initialize(t.Context())
	if err == nil {
		_ = exec.Detach()
	}
	return err
}

func welcomeFrame(id string) execMessage {
	payload, _ := json.Marshal(map[string]any{"version": helperProtocolVersion, "capabilities": []string{"terminal.v1", "health.v1", "exec.v1"}, "binding_secret": make([]byte, nativeBindingSize)})
	data, _ := json.Marshal(helperFrame{Type: "welcome", RequestID: id, Version: helperProtocolVersion, Payload: payload})
	return execMessage{kind: helperStructuredMessage, data: data}
}

func TestPipelinedExecStartsInOneFlight(t *testing.T) {
	if err := pipelinedExec(t, welcomeFrame, true); err != nil {
		t.Fatalf("pipelined exec start: %v", err)
	}
}

// A refused stream (admission reset or an error in reply to hello) never ran the request: not started, never uncertain.
func TestPipelinedExecRefusalIsNotStarted(t *testing.T) {
	cases := map[string]func(string) execMessage{
		"admission": func(string) execMessage {
			return execMessage{err: errors.Join(tailnet.ErrAdmission, errors.New("denied"))}
		},
		// P-25: a policy-denied exec read the host's refusal as the bare stream reset and was reported as uncertain.
		"bare refusal reset": func(string) execMessage {
			return execMessage{err: &quic.StreamError{StreamID: 156, ErrorCode: native.AdmissionDenied, Remote: true}}
		},
		"bare temporary refusal reset": func(string) execMessage {
			return execMessage{err: &quic.StreamError{StreamID: 156, ErrorCode: native.AdmissionUnavailable, Remote: true}}
		},
		"hello": func(id string) execMessage {
			data, _ := json.Marshal(helperFrame{Type: "error", RequestID: id, Version: helperProtocolVersion, Payload: json.RawMessage(`{"code":"protocol_incompatible"}`)})
			return execMessage{kind: helperStructuredMessage, data: data}
		},
	}
	for name, first := range cases {
		err := pipelinedExec(t, first, false)
		var refused *errNotAdmitted
		if !errors.As(err, &refused) {
			t.Fatalf("%s refusal: %v, want errNotAdmitted (DialExec reports not started)", name, err)
		}
		// No uncertain marker anywhere in the chain: the local API and pb exec look for it with errors.As (P-25).
		var uncertain *ExecStartUncertainError
		var coded interface{ LocalAPICode() string }
		if errors.As(err, &uncertain) || errors.As(err, &coded) && coded.LocalAPICode() == "exec_start_uncertain" {
			t.Fatalf("%s refusal: %v carries the uncertain-start marker", name, err)
		}
	}
}

// A refusal the request's own write meets (the stream's admission already failed) is not started either.
func TestExecStartWriteRefusalIsNotStarted(t *testing.T) {
	message := &refusingWrites{execMessageConnection: newExecMessageConnection(), err: &native.AdmissionRefusal{Code: native.AdmissionDenied}}
	_, err := helperRequestSyncOperation(t.Context(), message, "exec.v1", "operation_exec_1", json.RawMessage(`{}`), nil)
	var refused *errNotAdmitted
	var uncertain *ExecStartUncertainError
	if !errors.As(err, &refused) || errors.As(err, &uncertain) {
		t.Fatalf("start request write refused: %v, want errNotAdmitted and no uncertain marker", err)
	}
}

// The start request carries this invocation's reference, so the machine runs and reports the command under the
// reference pb shows (before, the machine reported a failed exec under a reference of its own).
func TestExecStartRequestCarriesTheSupportReference(t *testing.T) {
	reference := supportref.New()
	message := &refusingWrites{execMessageConnection: newExecMessageConnection(), err: &native.AdmissionRefusal{Code: native.AdmissionDenied}}
	_, _ = helperRequestSyncOperation(supportref.WithContext(t.Context(), reference), message, "exec.v1", "operation_exec_1", json.RawMessage(`{}`), nil)
	var sent helperFrame
	if json.Unmarshal(message.written, &sent) != nil || sent.SupportReference != reference {
		t.Fatalf("start request %s, want support_reference %q", message.written, reference)
	}
}

type refusingWrites struct {
	*execMessageConnection
	err     error
	written []byte
}

func (r *refusingWrites) WriteMessage(_ context.Context, _ helperMessageType, data []byte) error {
	r.written = append([]byte(nil), data...)
	return r.err
}

// Anything else in place of the welcome fails closed, and since the start request may have reached the host it is
// uncertain, never "not started": a lost transport, or the start response arriving before the welcome.
func TestPipelinedExecOutOfOrderOrLostWelcomeIsUncertain(t *testing.T) {
	cases := map[string]func(string) execMessage{
		"lost": func(string) execMessage { return execMessage{err: io.ErrUnexpectedEOF} },
		// Only the host's refusal codes mean "never ran": an orderly or other reset, or one this side sent, may follow a start.
		"other reset": func(string) execMessage {
			return execMessage{err: &quic.StreamError{StreamID: 156, ErrorCode: native.StreamAborted, Remote: true}}
		},
		"local refusal code": func(string) execMessage {
			return execMessage{err: &quic.StreamError{StreamID: 156, ErrorCode: native.AdmissionDenied, Remote: false}}
		},
		"response first": func(id string) execMessage {
			data, _ := json.Marshal(helperFrame{Type: "response", RequestID: id, Version: helperProtocolVersion})
			return execMessage{kind: helperStructuredMessage, data: data}
		},
	}
	for name, first := range cases {
		err := pipelinedExec(t, first, true)
		var refused *errNotAdmitted
		var uncertain *ExecStartUncertainError
		if err == nil || errors.As(err, &refused) || !errors.As(err, &uncertain) {
			t.Fatalf("%s: %v, want an uncertain start failure", name, err)
		}
	}
}
