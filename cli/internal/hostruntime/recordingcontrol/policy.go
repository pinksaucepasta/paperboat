// Package recordingcontrol is the runtime half of session recordings: it holds the machine's
// recording policy of each workspace, decides who may start and stop a recording, starts the recordings admin rules
// ask for, and reports every recording to Paperboat through the host's audit queue. The session
// owner (hostruntime/recordings) does the recording itself.
package recordingcontrol

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/pinksaucepasta/paperboat/shared/wirejson"
)

// policyLimit bounds the server's answer: for each workspace, 100 key generations are 200 KiB and a team of 10,000
// names three lists of accounts.
const policyLimit = 8 << 20

// Fetcher reads the machine's recording policies with the machine's own credential.
type Fetcher struct {
	ServerURL string
	Client    *http.Client
	Tokens    interface {
		Token(context.Context) (string, error)
	}
	Proofs interface {
		Proof(context.Context, string, string, string, []byte) ([]byte, error)
	}
	OperationID func() (string, error)
}

func (f *Fetcher) Fetch(ctx context.Context) (wire.Policies, error) {
	var policies wire.Policies
	if err := f.call(ctx, http.MethodGet, wire.PolicyPath, nil, &policies); err != nil {
		return wire.Policies{}, fmt.Errorf("recording policy: %w", err)
	}
	return policies, nil
}

// refusal is an answer other than 200, with the error code it names.
type refusal struct {
	status int
	code   string
}

func (r *refusal) Error() string {
	return strings.TrimSpace(fmt.Sprintf("the server answered %d %s", r.status, r.code))
}

// call sends one request with the machine's credential and proof and decodes the answer's data envelope (the shape
// every Paperboat answer has) into out. A non-200 answer is a *refusal.
func (f *Fetcher) call(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	request, err := http.NewRequestWithContext(ctx, method, f.ServerURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	token, err := f.Tokens.Token(ctx)
	if err != nil {
		return fmt.Errorf("runtime credential: %w", err)
	}
	operationID, err := f.OperationID()
	if err != nil {
		return err
	}
	proof, err := f.Proofs.Proof(ctx, operationID, method, path, body)
	if err != nil {
		return fmt.Errorf("machine proof: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
	if in != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := f.Client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, policyLimit+1))
	if err != nil {
		return fmt.Errorf("read the answer: %w", err)
	}
	if response.StatusCode != http.StatusOK || len(answer) > policyLimit {
		var failed struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(answer, &failed) // a proxy's answer has no code
		return &refusal{response.StatusCode, failed.Error.Code}
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := wirejson.Decode(answer, &envelope); err != nil || len(envelope.Data) == 0 {
		return errors.New("the answer has no data")
	}
	return wirejson.Decode(envelope.Data, out)
}

// cached is what the machine keeps across restarts: each workspace's last policy and the key it pinned there. The pin
// stays even when the policy is replaced, so the server can never swap a workspace's key unsigned.
type cached struct {
	Workspaces []cachedPolicy `json:"workspaces"`
}

type cachedPolicy struct {
	Policy wire.Policy `json:"policy"`
	Pinned *wire.Key   `json:"pinned,omitempty"`
}

// pin is the key pinned for teamID; a machine that left a workspace pins afresh when it returns.
func (c cached) pin(teamID string) *wire.Key {
	for _, w := range c.Workspaces {
		if w.Policy.TeamID == teamID {
			return w.Pinned
		}
	}
	return nil
}

// Policy is one workspace's current recording policy and its key, which this machine verified.
type Policy struct {
	wire.Policy
	Key *wire.Key // nil: no verified key, so nothing records
}

func (p Policy) Admin(accountID string) bool { return contains(p.AdminAccounts, accountID) }

func (p Policy) Records(accountID string) bool { return contains(p.RecordAccounts, accountID) }

// Usable reports whether this machine may record at all.
func (p Policy) Usable() bool {
	return p.Enabled && p.Key != nil && p.RetentionDays > 0 && p.DiskQuotaMB > 0
}

// manualStart is why accountID may not start a recording by hand here, nil when they may. Who may start comes before the
// key: someone who may not record is never told to set it up.
func (p Policy) manualStart(accountID string) error {
	switch {
	case p.Version == 0:
		return ErrPolicyPending
	case !p.Enabled && p.Disabled == wire.ErrorTeamPlanRequired:
		return ErrPlanRequired
	case !p.Enabled:
		return ErrOff
	case accountID == "" || p.ManualStart != wire.ManualStartAnyone && !p.Admin(accountID):
		return p.forbidden()
	case len(p.Keys) == 0:
		return ErrNoKey
	case p.Key == nil:
		return ErrKeyUnverified
	case !p.Usable():
		return ErrPolicyPending // a policy without a retention or quota is not a whole one
	}
	return nil
}

func (p Policy) forbidden() error {
	if wire.IsPersonalScope(p.TeamID) {
		return ErrOwnerOnly
	}
	return ErrForbidden
}

// Policies are the recording policies of the workspaces sessions may be opened in here; empty until the first arrives.
type Policies []Policy

// of is teamID's policy, or the zero Policy (nothing records) when this machine has none for it.
func (p Policies) of(teamID string) Policy {
	for _, policy := range p {
		if teamID != "" && policy.TeamID == teamID {
			return policy
		}
	}
	return Policy{}
}

// personal is the scope of the machine's owner, "" on a team's machine.
func (p Policies) personal() string {
	for _, policy := range p {
		if wire.IsPersonalScope(policy.TeamID) {
			return policy.TeamID
		}
	}
	return ""
}

// Caller is who opens, attaches to or records a session, and in which workspace.
type Caller struct {
	AccountID string
	// Workspace is wire.PersonalWorkspace or a team id. Signed: the server's credential names it. Unsigned, it is only what
	// the client asked for, or empty.
	Workspace string
	Signed    bool
	Exec      bool // a command, else a terminal
	// Resumed: the stream moves an existing attachment and names no workspace; the session's own stands.
	Resumed bool
}

// workspace is the recording scope of a session caller opens: what the server signed, else the one caller asked for if the
// server's own policies say it gives them this action here (Policy.TerminalAccounts, ExecAccounts), and without a wish the
// only one it can be. It is "" when that cannot be told: such a session is in nobody's recordings. ErrWorkspaceUnknown: nor
// may it start, because the workspace asked for does not give it, or a team that may be meant records caller.
func (p Policies) workspace(caller Caller) (string, error) {
	owner := p.personal()
	switch {
	case caller.Signed && caller.Workspace == wire.PersonalWorkspace:
		return owner, nil
	case caller.Signed:
		return caller.Workspace, nil
	case caller.Resumed || caller.AccountID == "" || len(p) == 0:
		return "", nil
	case owner == "" && len(p) == 1 && (caller.Workspace == "" || caller.Workspace == p[0].TeamID): // a team's machine has only that team
		return p[0].TeamID, nil
	case owner == wire.PersonalScope(caller.AccountID) && (caller.Workspace == "" || caller.Workspace == wire.PersonalWorkspace):
		return owner, nil
	case caller.Workspace != "":
		if p.of(caller.Workspace).opens(caller) {
			return caller.Workspace, nil
		}
		return "", ErrWorkspaceUnknown
	}
	var teams Policies
	for _, policy := range p {
		if policy.opens(caller) {
			teams = append(teams, policy)
		}
	}
	if len(teams) == 1 { // the only way caller reaches this machine
		return teams[0].TeamID, nil
	}
	for _, policy := range teams {
		if policy.Usable() && policy.Records(caller.AccountID) {
			return "", ErrWorkspaceUnknown
		}
	}
	return "", nil
}

// opens reports whether this team gives caller the terminal, or the command, they ask for.
func (p Policy) opens(caller Caller) bool {
	if caller.Exec {
		return contains(p.ExecAccounts, caller.AccountID)
	}
	return contains(p.TerminalAccounts, caller.AccountID)
}

func contains(values []string, value string) bool {
	for _, candidate := range values {
		if value != "" && candidate == value {
			return true
		}
	}
	return false
}

// PolicyStore owns the cached policies and the key pins.
type PolicyStore struct {
	path    string
	mu      sync.Mutex
	current cached
}

func OpenPolicyStore(path string) (*PolicyStore, error) {
	s := &PolicyStore{path: path}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the cached recording policy: %w", err)
	}
	if json.Unmarshal(data, &s.current) != nil {
		// A torn cache is refetched; the pin goes with it only if it cannot be read.
		s.current = cached{}
	}
	return s, nil
}

// Current returns the cached policies with their verified keys.
func (s *PolicyStore) Current() Policies {
	s.mu.Lock()
	defer s.mu.Unlock()
	policies, _ := s.current.verified()
	return policies
}

// verified checks each workspace's key against its own pin; a key that does not verify stops only its workspace.
func (c cached) verified() (Policies, error) {
	var out Policies
	var failed error
	for _, w := range c.Workspaces {
		key, err := verifiedKey(w.Policy, w.Pinned)
		out, failed = append(out, Policy{Policy: w.Policy, Key: key}), errors.Join(failed, err)
	}
	return out, failed
}

// Replace keeps newly fetched policies. In each workspace it pins the oldest key of the chain on first use, and the
// newest key is used only when every rotation from the pin to it is signed by its predecessor.
func (s *PolicyStore) Replace(fetched wire.Policies) (Policies, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := cached{}
	for _, policy := range fetched.Workspaces {
		w := cachedPolicy{Policy: policy, Pinned: s.current.pin(policy.TeamID)}
		if key, _ := verifiedKey(policy, w.Pinned); w.Pinned == nil && key != nil {
			first := policy.Keys[0]
			w.Pinned = &first
		}
		next.Workspaces = append(next.Workspaces, w)
	}
	if !reflect.DeepEqual(next, s.current) {
		encoded, err := json.Marshal(next)
		if err != nil {
			return nil, err
		}
		if err := atomicfile.Write(s.path, encoded, atomicfile.CurrentOwnerOptions(0o600)); err != nil {
			return nil, fmt.Errorf("cache the recording policy: %w", err)
		}
		s.current = next
	}
	return next.verified()
}

var ErrKeyUnverified = errors.New("the recording key does not follow the key this machine pinned")

// verifiedKey walks the chain from the pin (or, before any pin, from the chain's first key) and
// returns its newest key, or nil when the chain is empty or broken.
func verifiedKey(policy wire.Policy, pinned *wire.Key) (*wire.Key, error) {
	keys := policy.Keys
	if len(keys) == 0 {
		return nil, nil
	}
	start := 0
	if pinned != nil {
		start = -1
		for i, key := range keys {
			if key.Generation == pinned.Generation {
				start = i
			}
		}
		if start < 0 || !bytes.Equal(keys[start].PublicKey, pinned.PublicKey) || !bytes.Equal(keys[start].SigningPublicKey, pinned.SigningPublicKey) {
			return nil, ErrKeyUnverified
		}
	}
	if !keys[start].ValidKey() {
		return nil, ErrKeyUnverified
	}
	for i := start + 1; i < len(keys); i++ {
		if !wire.VerifyLink(policy.TeamID, keys[i-1], keys[i]) {
			return nil, ErrKeyUnverified
		}
	}
	newest := keys[len(keys)-1]
	return &newest, nil
}
