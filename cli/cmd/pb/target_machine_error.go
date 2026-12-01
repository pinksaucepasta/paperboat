package main

import (
	"errors"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// targetMachineError records which machine a command was aimed at, so a refusal that carries only the daemon's
// code ("could not reach the target machine") can say which one. It is transparent: Error and Unwrap are the
// cause's, so classification and every errors.As/Is match behave as without it.
type targetMachineError struct {
	machine string
	cause   error
}

func (e *targetMachineError) Error() string { return e.cause.Error() }
func (e *targetMachineError) Unwrap() error { return e.cause }

// withTargetMachine marks err with the machine the command targeted. A nil error, or an empty name, comes back as is.
func withTargetMachine(err error, name string) error {
	name = safeMachineLabel(name)
	if err == nil || name == "" {
		return err
	}
	return &targetMachineError{machine: name, cause: err}
}

// withTargetUserMachine is withTargetMachine for a resolved machine: its alias, else its ID.
func withTargetUserMachine(err error, machine api.UserMachine) error {
	name := machine.Alias
	if name == "" {
		name = machine.ID
	}
	return withTargetMachine(err, name)
}

// targetMachineName is the machine a command's error chain was marked with, or "".
func targetMachineName(err error) string {
	var target *targetMachineError
	if boundedErrorWalk(err, func(e error) bool { v, ok := e.(*targetMachineError); target = v; return ok }) {
		return target.machine
	}
	return ""
}

// safeMachineLabel keeps a machine name printable: control characters (an escape sequence in a name) are dropped
// and the length is bounded.
func safeMachineLabel(name string) string {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, name))
	if runes := []rune(name); len(runes) > 64 {
		name = string(runes[:64])
	}
	return name
}

// peerTransportUnavailableMessage is the "could not reach" sentence: it names the machine when the command knows it.
func peerTransportUnavailableMessage(machine string) string {
	subject := "the target machine"
	if machine != "" {
		subject = machine
	}
	return "Paperboat could not reach " + subject + ". It may be offline, or its network or Paperboat service is not ready yet. Check that its Runtime is ready in `pb status`, then retry."
}

// namedPeerTransportRefusal is the message for a peer_transport_unavailable refusal whose command marked its target.
func namedPeerTransportRefusal(owner error, err error) (string, bool) {
	var remote *localapi.RemoteError
	if !errors.As(owner, &remote) || remote.Code != "peer_transport_unavailable" {
		return "", false
	}
	name := targetMachineName(err)
	if name == "" {
		return "", false
	}
	return peerTransportUnavailableMessage(name), true
}
