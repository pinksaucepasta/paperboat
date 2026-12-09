// Package recipeenv is paperboatd's machine-wide recipe ENV (ARCH-SIMPLIFY 1.6, L9 contract P8).
//
// An administrator binds the machine to a recipe (`sudo pb pair pbr_…` -> admin op recipe-bind -> Bind):
// paperboatd writes root/recipe-binding.json (token id, recipe private key, machine key) and the host child
// enrolls the machine. paperboatd then fetches this machine's recipe itself, over its own TLS client, with a
// machine proof it signs from the identity in statedir.RuntimeDir() (POST /v1/machine-recipe), at start, on
// a recipe event and every 5 minutes. It applies the values with the systemenv backends only when the
// answer's token id equals the binding's and its machine id equals the machine the proof was signed for.
//
// Trust: the binding comes only from root (the login user cannot write root/); the identity files are only
// read (never created or rewritten) with owner and link checks, and select whose recipe is asked; the
// server-asserted token id is compared with the root-held binding (HPKE base mode has no sender
// authentication, so a wrap that opens proves nothing). A failed fetch, decrypt or check changes nothing;
// only the exact final answers (404 not_recipe_machine, 404 recipe_revoked, 401 machine_not_active) remove
// the ENV. A local user can therefore delay or force a removal (like an outage), never add a value.
package recipeenv

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/envname"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// Path is the control-plane route paperboatd reads its machine's recipe from.
const Path = "/v1/machine-recipe"

const (
	// DefaultInterval re-reads the recipe when no event arrives (a vault value edit moves no recipe topic).
	DefaultInterval = 5 * time.Minute
	maxToken        = 4 << 10
	maxBinding      = 4 << 10
	maxApplied      = 64 << 10
	maxResponse     = 1 << 20
	maxIdentity     = 32 << 10
	maxNames        = 256
	maxValue        = 32 << 10
	maxTotal        = 256 << 10
	requestTimeout  = 15 * time.Second
)

var (
	// ErrUnavailable answers Bind/Remove when paperboatd does not run as root/SYSTEM (user mode).
	ErrUnavailable = errors.New("unavailable: the service does not run as root")
	// ErrNotRunning answers Bind before Run started (nothing could enroll the machine).
	ErrNotRunning = errors.New("the recipe ENV service is not running yet; try again in a few seconds")
	// ErrInvalidToken is a token that is not a pbr_ recipe token.
	ErrInvalidToken = errors.New("that is not a recipe token (pbr_…)")
)

// Deps is what paperboatd gives Run. ControlURL comes from root/install.json only.
type Deps struct {
	ControlURL string
	// OwnerUID is the login user's uid (install record); the identity files must be owned by it. -1 skips
	// the owner check (Windows: the user/ ACL is set by the installer).
	OwnerUID int
	// Transport is the TLS transport; nil is a fresh transport without a proxy.
	Transport http.RoundTripper
	// Events wakes a refresh (the recipe machine-events topic, forwarded by the host child or paperboatd's
	// own event wait). Optional.
	Events <-chan struct{}
	// Enroll has the host child pair this machine from the token with exactly this key file (same machine
	// key as the binding, so both follow a rotate). Provided by paperboatd (P2/P6 + P3).
	Enroll func(ctx context.Context, token string, key recipekey.File) error
	// Interval overrides DefaultInterval (tests).
	Interval time.Duration

	// Test seams. Production leaves them zero.
	Env        *systemenv.Env
	ManagerFor func(systemenv.Env) systemenv.Manager
	Now        func() time.Time
	Privileged func() bool
	Log        func(msg string, args ...any)
}

// Applied is root/systemenv-applied.json: what paperboatd applied, so Remove removes exactly that.
type Applied struct {
	TokenID   string    `json:"token_id"`
	MachineID string    `json:"machine_id"`
	Names     []string  `json:"names"`
	SHA256    string    `json:"sha256"`
	Declined  bool      `json:"declined,omitempty"`
	AppliedAt time.Time `json:"applied_at"`
}

// Service is one paperboatd's recipe ENV state. All writes run under mu: one writer per machine scope.
type Service struct {
	deps Deps
	poke chan struct{}

	mu       sync.Mutex
	lastHash string // values applied since this service start; at start everything is re-applied once
}

var active atomic.Pointer[Service]

// New builds a Service; Run uses it. Exposed for tests and for paperboatd wiring that wants the value.
func New(deps Deps) *Service {
	if deps.Interval <= 0 {
		deps.Interval = DefaultInterval
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Privileged == nil {
		deps.Privileged = privileged
	}
	if deps.Log == nil {
		deps.Log = diagnosticlog.TryWarn
	}
	if deps.Transport == nil {
		deps.Transport = defaultTransport()
	}
	return &Service{deps: deps, poke: make(chan struct{}, 1)}
}

// Run applies the recipe ENV at start, on deps.Events and every interval until ctx ends. Not root/SYSTEM:
// it returns nil at once (no machine-wide ENV in user mode).
func Run(ctx context.Context, deps Deps) error {
	s := New(deps)
	if !s.deps.Privileged() {
		return nil
	}
	active.Store(s)
	defer active.CompareAndSwap(s, nil)
	return s.Run(ctx)
}

// Bind is the recipe-bind admin operation (administrator only, checked by the admin server).
func Bind(ctx context.Context, token string) error {
	s := active.Load()
	if s == nil {
		if !privileged() {
			return ErrUnavailable
		}
		return ErrNotRunning
	}
	return s.Bind(ctx, token)
}

// Remove is the recipe-remove admin operation: the binding and exactly the ENV it applied go.
func Remove(ctx context.Context) error {
	if s := active.Load(); s != nil {
		return s.Remove(ctx)
	}
	if !privileged() {
		return ErrUnavailable
	}
	return New(Deps{}).Remove(ctx)
}

// Run is the loop of Run.
func (s *Service) Run(ctx context.Context) error {
	ticker := time.NewTicker(s.deps.Interval)
	defer ticker.Stop()
	for {
		s.Refresh(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		case <-s.deps.Events:
		case <-s.poke:
		}
	}
}

// Bind validates the token, writes the binding (root only, 0600) and has the host child enroll.
func (s *Service) Bind(ctx context.Context, token string) error {
	if !s.deps.Privileged() {
		return ErrUnavailable
	}
	if len(token) > maxToken {
		return ErrInvalidToken
	}
	parsed, err := recipe.ParseToken(token)
	if err != nil {
		return ErrInvalidToken
	}
	key, err := recipekey.New(parsed)
	if err != nil {
		return err
	}
	s.mu.Lock()
	err = saveBinding(key)
	s.mu.Unlock()
	if err != nil {
		return fmt.Errorf("save the recipe binding: %w", err)
	}
	if s.deps.Enroll != nil {
		if err := s.deps.Enroll(ctx, strings.TrimSpace(token), key); err != nil {
			return fmt.Errorf("pair this machine from the recipe: %w", err)
		}
	}
	s.Poke()
	return nil
}

// Remove takes out the ENV recorded in root/systemenv-applied.json and the binding.
func (s *Service) Remove(context.Context) error {
	if !s.deps.Privileged() {
		return ErrUnavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.removeApplied("recipe binding removed")
	if rmErr := os.Remove(statedir.RecipeBindingFile()); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		err = errors.Join(err, rmErr)
	}
	return err
}

// Poke asks the loop for a refresh now.
func (s *Service) Poke() {
	select {
	case s.poke <- struct{}{}:
	default:
	}
}

// Refresh runs one fetch-and-apply. Every failure keeps what is installed.
func (s *Service) Refresh(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	binding, bound, err := loadBinding()
	if err != nil {
		s.deps.Log("recipe ENV: the recipe binding is unusable; nothing changed", "error", err)
		return
	}
	if !bound {
		// No binding, no machine-wide ENV: a binding removed by root takes what it applied with it.
		if err := s.removeApplied("no recipe binding"); err != nil {
			s.deps.Log("recipe ENV: removing the ENV of a removed binding failed", "error", err)
		}
		return
	}
	answer, final, err := s.fetch(ctx)
	switch {
	case final != "":
		if err := s.removeApplied(final); err != nil {
			s.deps.Log("recipe ENV: removal failed", "reason", final, "error", err)
		}
		return
	case err != nil:
		if ctx.Err() == nil {
			s.deps.Log("recipe ENV: reading this machine's recipe failed; nothing changed", "error", err)
		}
		return
	}
	if answer.TokenID != binding.TokenID || answer.MachineID == "" || answer.MachineID != answer.signedFor {
		s.deps.Log("recipe ENV: the answer is for another recipe or machine; nothing changed")
		return
	}
	if len(answer.MachineKey) > 0 {
		rotated, changed, err := recipekey.RotatedKey(binding, answer.MachineKey)
		if err != nil {
			s.deps.Log("recipe ENV: the rotated recipe key does not open with the bound machine key; nothing changed", "error", err)
			return
		}
		if changed {
			if err := saveBinding(rotated); err != nil {
				s.deps.Log("recipe ENV: saving the rotated recipe key failed; nothing changed", "error", err)
				return
			}
			binding = rotated
		}
	}
	vaults := make([]recipekey.Vault, 0, len(answer.Vaults))
	for _, v := range answer.Vaults {
		vaults = append(vaults, recipekey.Vault{Name: v.Name, KeyEpoch: v.KeyEpoch, Envelope: v.Envelope, Wrapped: v.Wrapped})
	}
	values, err := recipekey.Open(binding, vaults, func(name, value string) bool {
		return envname.Valid(name) && !strings.ContainsRune(value, 0)
	})
	if err != nil {
		s.deps.Log("recipe ENV: the vaults do not open; nothing changed", "error", err)
		return
	}
	values = systemenv.Filter(values)
	if err := withinLimits(values); err != nil {
		s.deps.Log("recipe ENV: the recipe's values exceed the limits; nothing changed", "error", err)
		return
	}
	s.apply(answer, values)
}

func (s *Service) apply(answer machineRecipe, values map[string]string) {
	env := s.env()
	manager := s.manager(env)
	want := wantsMachineEnv(answer.Recipe)
	sum := hashValues(want, values)
	if sum == s.lastHash {
		return // unchanged since this service start: no file rewrite, no launchctl/systemctl/registry calls
	}
	record := Applied{TokenID: answer.TokenID, MachineID: answer.MachineID, SHA256: sum, AppliedAt: s.deps.Now().UTC()}
	var err error
	if want {
		record.Names = sortedNames(values)
		_, err = env.Install(values, manager)
	} else {
		record.Declined = true
		_, err = env.Decline(manager)
	}
	// The record is written even after a partial failure: Remove must find what may have been applied.
	if recErr := saveApplied(record); recErr != nil {
		err = errors.Join(err, recErr)
	}
	if err != nil {
		s.deps.Log("recipe ENV: applying failed; retrying on the next refresh", "error", err)
		s.lastHash = ""
		return
	}
	s.lastHash = sum
}

// removeApplied removes the machine-wide ENV only when root/systemenv-applied.json says paperboatd applied
// it, then the record. Without the record nothing is touched.
func (s *Service) removeApplied(reason string) error {
	if _, ok, err := loadApplied(); err != nil || !ok {
		return err
	}
	env := s.env()
	_, err := env.Remove(s.manager(env))
	if err != nil {
		return fmt.Errorf("remove the recipe ENV (%s): %w", reason, err)
	}
	s.lastHash = ""
	if err := os.Remove(statedir.SystemEnvAppliedFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *Service) env() systemenv.Env {
	if s.deps.Env != nil {
		return *s.deps.Env
	}
	env := systemenv.Host(runtime.GOOS)
	env.Home, env.UserHome = "", "" // paperboatd writes the machine scope only, never into a home
	return env
}

func (s *Service) manager(env systemenv.Env) systemenv.Manager {
	if s.deps.ManagerFor != nil {
		return s.deps.ManagerFor(env)
	}
	return systemenv.HostManager(env)
}

type machineVault struct {
	Name     string `json:"name"`
	KeyEpoch int    `json:"key_epoch"`
	Revision int64  `json:"revision"`
	Envelope []byte `json:"envelope"`
	Wrapped  []byte `json:"wrapped"`
}

// machineRecipe is the answer of POST /v1/machine-recipe (server recipes.MachineRecipeAnswer).
type machineRecipe struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Revision   int64           `json:"revision"`
	Recipe     json.RawMessage `json:"recipe"`
	Vaults     []machineVault  `json:"vaults"`
	MachineKey []byte          `json:"machine_key,omitempty"`
	TokenID    string          `json:"token_id"`
	MachineID  string          `json:"machine_id"`

	signedFor string // the machine id of the identity the request was signed with
}

// fetch reads the recipe. final is set (and the ENV must go) only on the exact final answers.
func (s *Service) fetch(ctx context.Context) (machineRecipe, string, error) {
	endpoint, err := endpointURL(s.deps.ControlURL)
	if err != nil {
		return machineRecipe{}, "", err
	}
	keyDocument, err := readUserFile(filepath.Join(statedir.RuntimeDir(), enrollment.IdentityKeyFile), 4096, s.deps.OwnerUID)
	if err != nil {
		return machineRecipe{}, "", fmt.Errorf("read the machine identity: %w", err)
	}
	runtimeDocument, err := readUserFile(filepath.Join(statedir.RuntimeDir(), enrollment.RuntimeIdentityFile), maxIdentity, s.deps.OwnerUID)
	if err != nil {
		return machineRecipe{}, "", fmt.Errorf("read the machine identity: %w", err)
	}
	operation, err := operationID()
	if err != nil {
		return machineRecipe{}, "", err
	}
	body := []byte("{}")
	signed, err := enrollment.SignFromDocuments(keyDocument, runtimeDocument, s.deps.Now(), operation, http.MethodPost, Path, body)
	if err != nil {
		return machineRecipe{}, "", fmt.Errorf("sign the machine recipe request: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return machineRecipe{}, "", err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("X-Paperboat-Machine-Identity", signed.Credential)
	request.Header.Set("X-Paperboat-Machine-Proof", encodeProof(signed.Proof))
	request.Header.Set("Idempotency-Key", operation)
	client := &http.Client{
		Transport:     s.deps.Transport,
		Timeout:       requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	response, err := client.Do(request)
	if err != nil {
		return machineRecipe{}, "", err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if err != nil {
		return machineRecipe{}, "", err
	}
	if len(data) > maxResponse {
		return machineRecipe{}, "", errors.New("the machine recipe answer is too large")
	}
	if response.StatusCode != http.StatusOK {
		code := errorCode(data)
		if final := finalAnswer(response.StatusCode, code); final != "" {
			return machineRecipe{}, final, nil
		}
		return machineRecipe{}, "", fmt.Errorf("the control plane answered %d %s", response.StatusCode, code)
	}
	var answer machineRecipe
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&answer); err != nil {
		return machineRecipe{}, "", fmt.Errorf("the machine recipe answer is invalid: %w", err)
	}
	if decoder.More() {
		return machineRecipe{}, "", errors.New("the machine recipe answer is invalid: trailing data")
	}
	answer.signedFor = signed.MachineID
	return answer, "", nil
}

// finalAnswer is the reason for a removal, or "" when the answer must change nothing.
func finalAnswer(status int, code string) string {
	switch {
	case status == http.StatusNotFound && code == "not_recipe_machine":
		return "this machine is not a recipe machine"
	case status == http.StatusNotFound && code == "recipe_revoked":
		return "the recipe was revoked"
	case status == http.StatusUnauthorized && code == "machine_not_active":
		return "this machine was removed"
	}
	return ""
}

func errorCode(data []byte) string {
	var envelope struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &envelope) != nil {
		return ""
	}
	return envelope.Error.Code
}

func endpointURL(controlURL string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(controlURL))
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("the install record has no valid https control URL")
	}
	return strings.TrimRight(parsed.String(), "/") + Path, nil
}

func defaultTransport() http.RoundTripper {
	base, _ := http.DefaultTransport.(*http.Transport)
	if base == nil {
		return &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	}
	transport := base.Clone()
	transport.Proxy = nil // root's request never goes through a proxy the login user could set
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	}
	transport.TLSClientConfig.MinVersion = tls.VersionTLS12
	return transport
}

func encodeProof(proof []byte) string { return base64.RawURLEncoding.EncodeToString(proof) }

func operationID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// wantsMachineEnv: the recipe has an "env" section that does not set "shell": false.
func wantsMachineEnv(spec json.RawMessage) bool {
	var r struct {
		Env *struct {
			Shell *bool `json:"shell"`
		} `json:"env"`
	}
	if json.Unmarshal(spec, &r) != nil || r.Env == nil {
		return false
	}
	return r.Env.Shell == nil || *r.Env.Shell
}

func withinLimits(values map[string]string) error {
	if len(values) > maxNames {
		return fmt.Errorf("%d names (limit %d)", len(values), maxNames)
	}
	total := 0
	for name, value := range values {
		if len(value) > maxValue {
			return fmt.Errorf("%s is %d bytes (limit %d)", name, len(value), maxValue)
		}
		total += len(name) + len(value)
	}
	if total > maxTotal {
		return fmt.Errorf("%d bytes in all (limit %d)", total, maxTotal)
	}
	return nil
}

func hashValues(want bool, values map[string]string) string {
	h := sha256.New()
	if !want {
		h.Write([]byte("declined\x00"))
	}
	for _, name := range sortedNames(values) {
		h.Write([]byte(name))
		h.Write([]byte{0})
		h.Write([]byte(values[name]))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func sortedNames(values map[string]string) []string {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// loadBinding reads root/recipe-binding.json with statedir's trusted-file checks. ok is false when absent.
func loadBinding() (recipekey.File, bool, error) {
	data, err := statedir.ReadRootFile(statedir.RecipeBindingFile(), maxBinding)
	if errors.Is(err, os.ErrNotExist) {
		return recipekey.File{}, false, nil
	}
	if err != nil {
		return recipekey.File{}, false, err
	}
	f, err := recipekey.Parse(data)
	if err != nil {
		return recipekey.File{}, false, err
	}
	return f, true, nil
}

func saveBinding(f recipekey.File) error {
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return statedir.WriteRootFile(statedir.RecipeBindingFile(), data)
}

func loadApplied() (Applied, bool, error) {
	data, err := statedir.ReadRootFile(statedir.SystemEnvAppliedFile(), maxApplied)
	if errors.Is(err, os.ErrNotExist) {
		return Applied{}, false, nil
	}
	if err != nil {
		return Applied{}, false, err
	}
	var record Applied
	if err := json.Unmarshal(data, &record); err != nil {
		// A damaged record still means paperboatd applied something: remove it.
		return Applied{}, true, nil
	}
	return record, true, nil
}

func saveApplied(record Applied) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return statedir.WriteRootFile(statedir.SystemEnvAppliedFile(), data)
}
