package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
)

// mcpApprovalWait is how long the person has to answer.
const mcpApprovalWait = 10 * time.Minute

// mcpApprovalID names the one question a call asks the person.
const mcpApprovalID = "approve"

// approve is nil when the person approved this exact call, and otherwise the result to return instead: a refusal, or the
// question. The question is an MCP input request (elicitation): the client shows it to the person and retries the call
// with their answer, on every protocol version (the SDK asks on the server's behalf for older clients). The agent behind
// the client never sees the answer and cannot give it. With no way to ask, the call is refused (Teleport denies by
// default too: teleport lib/srv/mcp/session.go).
// shortcut: this trusts the MCP client to really ask a person, as every elicitation does; a script that plays the client
// can approve for itself, but such a script can also run pb. The hosted server asks in the console instead.
func (s *mcpServer) approve(request *mcp.CallToolRequest, tool, why string, arguments []byte) *mcp.CallToolResult {
	if len(why) > mcpcatalog.MaxQuestion {
		return mcpcatalog.ErrorResult(tool + " needs the person's approval, but the question is too long to show them. Nothing was changed: shorten the arguments.")
	}
	capabilities := request.ClientCapabilities()
	if capabilities == nil || capabilities.Elicitation == nil {
		return mcpcatalog.ErrorResult(fmt.Sprintf("%s needs the person's approval, and this MCP client cannot ask them (it does not support elicitation). Nothing was changed. Tell the person what you wanted, so they can do it with pb or in the console: %s", tool, why))
	}
	params := request.Params
	if params.RequestState == "" {
		return &mcp.CallToolResult{
			RequestState: s.approvals.issue(tool, arguments),
			InputRequests: mcp.InputRequestMap{mcpApprovalID: &mcp.ElicitParams{
				Message:         "An AI agent wants to do this with your Paperboat account:\n" + why,
				RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{}},
			}},
		}
	}
	if !s.approvals.spend(params.RequestState, tool, arguments) {
		return mcpcatalog.ErrorResult("the approval for " + tool + " does not match this call or has expired; call the tool again")
	}
	if answer, _ := params.InputResponses[mcpApprovalID].(*mcp.ElicitResult); answer == nil || answer.Action != "accept" {
		return mcpcatalog.ErrorResult("the person did not approve this. Nothing was changed. Ask them what they want instead.")
	}
	return nil
}

// mcpApprovals binds an approval to the exact call it was asked for: the state handed to the client is a keyed hash of
// the tool, its arguments, the time and a random nonce (two equal calls get two approvals), valid for mcpApprovalWait
// and for one use.
type mcpApprovals struct {
	key  [32]byte
	mu   sync.Mutex
	used map[string]time.Time
}

func newMCPApprovals() *mcpApprovals {
	approvals := &mcpApprovals{used: map[string]time.Time{}}
	_, _ = rand.Read(approvals.key[:]) // never fails (crypto/rand)
	return approvals
}

const mcpNonceBytes = 16

func (a *mcpApprovals) mac(issued uint64, nonce []byte, tool string, arguments []byte) []byte {
	mac := hmac.New(sha256.New, a.key[:])
	mac.Write(binary.BigEndian.AppendUint64(nil, issued))
	mac.Write(nonce)
	mac.Write([]byte(tool))
	mac.Write([]byte{0})
	mac.Write(arguments)
	return mac.Sum(nil)
}

func (a *mcpApprovals) issue(tool string, arguments []byte) string {
	now := uint64(time.Now().Unix())
	nonce := make([]byte, mcpNonceBytes)
	_, _ = rand.Read(nonce)
	state := append(binary.BigEndian.AppendUint64(nil, now), nonce...)
	return base64.RawURLEncoding.EncodeToString(append(state, a.mac(now, nonce, tool, arguments)...))
}

// spend reports whether state was issued for exactly this call, is not expired and was not used before, and uses it up.
func (a *mcpApprovals) spend(state, tool string, arguments []byte) bool {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(state)
	if err != nil || len(raw) != 8+mcpNonceBytes+sha256.Size {
		return false
	}
	issued, nonce := binary.BigEndian.Uint64(raw), raw[8:8+mcpNonceBytes]
	age := time.Since(time.Unix(int64(issued), 0))
	if !hmac.Equal(raw[8+mcpNonceBytes:], a.mac(issued, nonce, tool, arguments)) || age < -time.Minute || age > mcpApprovalWait {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, spent := a.used[state]; spent {
		return false
	}
	for old, at := range a.used { // forget what has expired anyway
		if time.Since(at) > 2*mcpApprovalWait {
			delete(a.used, old)
		}
	}
	a.used[state] = time.Now()
	return true
}
