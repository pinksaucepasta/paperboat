package tunnel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/shared/peerconsumer"
	"github.com/pinksaucepasta/paperboat/shared/storedfiles"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

const (
	// terminalDetailsBudget is how long a list waits for machines; one that did not answer shows without details.
	terminalDetailsBudget = 3 * time.Second
	// terminalDetailsMachines is how many machines are asked at once, so a list over many opens few connections.
	terminalDetailsMachines = 8
	// maxTerminalDetailsAnswer bounds one machine's answer; it fits a control frame.
	maxTerminalDetailsAnswer = 64 << 10
)

// TerminalDetailsDialer opens one machine's answer: LocalPeerTunnel through this computer's daemon, PeerTerminalTunnel in
// the app.
type TerminalDetailsDialer interface {
	DialTerminalDetails(ctx context.Context, info resolver.ConnectInfo, operationID string, request terminaldetails.Request) (Conn, error)
}

// ReadTerminalDetails asks the granted machines what their terminals show and who is attached, a few at a time, and
// returns what they said within the budget, by session.
func ReadTerminalDetails(ctx context.Context, dialer TerminalDetailsDialer, grants []terminaldetails.Grant) map[string]terminaldetails.Session {
	return readDetails(ctx, dialer, grants, func(answer terminaldetails.Answer, grant terminaldetails.Grant) map[string]terminaldetails.Session {
		return answer.Of(grant.SessionIDs)
	})
}

// ReadFileLists has the granted machines open file lists, and returns the files by request.
func ReadFileLists(ctx context.Context, dialer TerminalDetailsDialer, grants []terminaldetails.Grant) map[string][]storedfiles.File {
	return readDetails(ctx, dialer, grants, func(answer terminaldetails.Answer, grant terminaldetails.Grant) map[string][]storedfiles.File {
		return answer.FilesOf(grant.Lists)
	})
}

func readDetails[T any](ctx context.Context, dialer TerminalDetailsDialer, grants []terminaldetails.Grant, of func(terminaldetails.Answer, terminaldetails.Grant) map[string]T) map[string]T {
	ctx, cancel := context.WithTimeout(ctx, terminalDetailsBudget)
	defer cancel()
	out := map[string]T{}
	answers := make(chan map[string]T)
	slots := make(chan struct{}, terminalDetailsMachines)
	var asking sync.WaitGroup
	for _, machine := range byMachine(grants) {
		asking.Go(func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				return
			}
			for _, grant := range machine { // one connection per machine
				answer, err := readTerminalDetails(ctx, dialer, grant)
				if err != nil {
					return
				}
				select {
				case answers <- of(answer, grant):
				case <-ctx.Done():
					return
				}
			}
		})
	}
	go func() { asking.Wait(); close(answers) }()
	for {
		select {
		case answer, open := <-answers:
			if !open {
				return out
			}
			for id, details := range answer {
				out[id] = details
			}
		case <-ctx.Done():
			return out
		}
	}
}

func byMachine(grants []terminaldetails.Grant) [][]terminaldetails.Grant {
	var out [][]terminaldetails.Grant
	for _, grant := range grants {
		at := slices.IndexFunc(out, func(group []terminaldetails.Grant) bool { return group[0].MachineID == grant.MachineID })
		if at < 0 {
			out = append(out, []terminaldetails.Grant{grant})
			continue
		}
		out[at] = append(out[at], grant)
	}
	return out
}

func readTerminalDetails(ctx context.Context, dialer TerminalDetailsDialer, grant terminaldetails.Grant) (terminaldetails.Answer, error) {
	info := resolver.ConnectInfo{TargetKind: "machine", MachineID: grant.MachineID, MachineGeneration: uint64(max(grant.MachineGeneration, 0)), Terminal: &resolver.TerminalTarget{EnvironmentID: grant.EnvironmentID,
		Auth: resolver.AuthTarget{Token: grant.Credential, ExpiresAt: grant.ExpiresAt.UTC().Format(time.RFC3339), ResourceID: grant.AccessSessionID}}}
	var answer terminaldetails.Answer
	stream, err := dialer.DialTerminalDetails(ctx, info, "op_"+uuid.NewString(), terminaldetails.Request{Action: terminaldetails.Action, SessionIDs: grant.SessionIDs, Lists: grant.Lists})
	if err != nil {
		return answer, err
	}
	defer stream.Close()
	defer context.AfterFunc(ctx, func() { _ = stream.Close() })()
	raw, err := io.ReadAll(io.LimitReader(stream, maxTerminalDetailsAnswer+1))
	if err != nil {
		return answer, err
	}
	if len(raw) > maxTerminalDetailsAnswer || json.Unmarshal(raw, &answer) != nil {
		return answer, errors.New("the machine's terminal details are invalid")
	}
	return answer, nil
}

func (t LocalPeerTunnel) DialTerminalDetails(ctx context.Context, info resolver.ConnectInfo, operationID string, ask terminaldetails.Request) (Conn, error) {
	request, err := t.request(info, peerconsumer.TerminalDetails, operationID, ask) // the credential travels beside it
	if err != nil {
		return nil, err
	}
	stream, err := t.Client.OpenPeerStream(ctx, request)
	if err != nil {
		return nil, err
	}
	return &sshStreamConn{ReadWriteCloser: stream}, nil
}

// DialTerminalDetails asks the machine and returns its answer as one JSON document.
func (t *PeerTerminalTunnel) DialTerminalDetails(ctx context.Context, info resolver.ConnectInfo, operationID string, ask terminaldetails.Request) (Conn, error) {
	return t.dial(ctx, info, peerconsumer.TerminalDetails, peerApplication{operationID: operationID, helper: func(ctx context.Context, message helperMessageConnection, _ *resolver.TerminalTarget) (Conn, error) {
		defer message.Close()
		payload, err := json.Marshal(ask)
		if err != nil {
			return nil, err
		}
		frame, err := helperRequestSyncOperation(ctx, message, terminaldetails.Capability, operationID, payload, nil)
		if err != nil {
			return nil, err
		}
		var response struct {
			Result json.RawMessage `json:"result"`
		}
		if json.Unmarshal(frame.Payload, &response) != nil || len(response.Result) == 0 {
			return nil, errors.New("invalid terminal details response")
		}
		return &sshStreamConn{ReadWriteCloser: answerStream{bytes.NewReader(response.Result)}}, nil
	}})
}

// answerStream is a finished answer read as a stream.
type answerStream struct{ *bytes.Reader }

func (answerStream) Write([]byte) (int, error) {
	return 0, errors.New("terminal details are read-only")
}
func (answerStream) Close() error { return nil }
