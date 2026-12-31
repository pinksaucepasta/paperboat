// Package recipeenv is paperboatd's machine-wide recipe ENV (ARCH-SIMPLIFY 1.6; L9 contract P8, amendment A7/B8).
//
// An administrator binds the machine to a recipe (`sudo pb pair pbr_…` -> admin op recipe-bind -> Bind): paperboatd
// starts the recipe session from the token itself, hands the host child only that session and root's recipe key
// (work socket POST /v1/local/recipe/enroll, answering machine id, identity public key, token id and machine public
// key) and writes them plus the recipe key into root/recipe-binding.json. The pbr_ token never leaves root.
// root/ is the only source of the recipe key; root never reads the user/ copy or any file inside user/.
//
// paperboatd then fetches this machine's recipe itself over its own TLS client (POST /v1/machine-recipe) at start, on
// a recipe event and every 5 minutes. The machine proof comes from `pb daemon __userdir machine-proof`, run as the
// login user (UserSideMachineProof); paperboatd checks that the proof is signed by the bound identity key and covers
// exactly its request before sending it. Values are applied with the systemenv backends only when the answer's token
// id and machine id equal the binding's.
//
// Trust: the binding comes only from root; the login user can only withhold a proof (like an outage). HPKE base mode
// has no sender authentication, so a vault that opens proves nothing: the server-asserted token id and machine id are
// compared with the root-held binding. A failed fetch, decrypt or check changes nothing; only the exact final answers
// (404 not_recipe_machine, 404 recipe_revoked, 401 machine_not_active) remove the ENV, and only what
// root/systemenv-applied.json records paperboatd applied.
package recipeenv

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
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
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/envname"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// Path is the control-plane route paperboatd reads its machine's recipe from.
const Path = "/v1/machine-recipe"

// requestBody is the fixed body of every machine-recipe request; the proof covers its hash.
var requestBody = []byte("{}")

const (
	// DefaultInterval re-reads the recipe when no event arrives (a vault value edit moves no recipe topic).
	DefaultInterval = 5 * time.Minute
	maxToken        = 4 << 10
	maxBinding      = 8 << 10
	maxApplied      = 64 << 10
	maxResponse     = 1 << 20
	maxProofOutput  = 64 << 10
	maxCredential   = 8 << 10
	maxProof        = 8 << 10
	maxMachineID    = 128
	maxNames        = 256
	maxValue        = 32 << 10
	maxTotal        = 256 << 10
	// Windows builds every process environment from HKLM: keep well under its 32,767-character variable limit and
	// leave the block room for Windows' own values (counted in UTF-16 units with "=" and the terminator).
	windowsMaxValue = 8 << 10
	windowsMaxTotal = 16 << 10
	requestTimeout  = 15 * time.Second
)

const (
	// DefaultEventGap spaces refreshes woken by recipe events: each costs a helper process and a TLS request, and the
	// login user's host child can emit events at will. The timer and Bind's poke are not spaced.
	DefaultEventGap = 30 * time.Second
	// DefaultProofTimeout bounds the login user's proof helper: a hung helper must not hold mu (Bind/Remove wait on it).
	DefaultProofTimeout = 10 * time.Second
)

var (
	// ErrUnavailable answers Bind/Remove when paperboatd does not run as root/SYSTEM (user mode).
	ErrUnavailable = errors.New("unavailable: the service does not run as root")
	// ErrNotRunning answers Bind before Run started (nothing could enroll the machine).
	ErrNotRunning = errors.New("the recipe ENV service is not running yet; try again in a few seconds")
	// ErrInvalidToken is a token that is not a pbr_ recipe token.
	ErrInvalidToken = errors.New("that is not a recipe token (pbr_…)")
)

// EnrollRequest is the body of the host child's POST /v1/local/recipe/enroll (contract A7 as amended for P8 #8/#9):
// the recipe session root started from the token (limited to pairing this machine) and root's recipe key, which the
// host child saves as is. It carries a session and a private key: never log it.
type EnrollRequest struct {
	Session   clientapi.TokenSet `json:"session"`
	RecipeKey recipekey.File     `json:"recipe_key"`
	// Name is the machine name for setup (pb pair --name; ValidName), empty for the host name.
	Name string `json:"name,omitempty"`
}

// ValidName bounds a recipe pairing's machine name: at most 128 bytes of UTF-8 without control characters, not
// starting with "-" (it becomes a pb setup argument).
func ValidName(name string) bool {
	if name == "" || len(name) > 128 || !utf8.ValidString(name) || strings.HasPrefix(name, "-") {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// Enrollment is the host child's answer to POST /v1/local/recipe/enroll (P3).
type Enrollment struct {
	MachineID         string `json:"machine_id"`
	IdentityPublicKey string `json:"identity_public_key"` // ed25519, base64 (URL or standard, padded or not)
	TokenID           string `json:"token_id"`
	// MachinePublicKey is the public half of the recipe machine key the host child saved and reported to the server
	// (base64). It must equal MachinePublic() of the key root sent, or the binding is refused (L9 D2).
	MachinePublicKey string `json:"machine_public_key"`
}

// NotKeptError is an enrollment the host child ended without keeping the recipe session: it failed before signing
// in with it, or put the previous sign-in back because nothing reached the server (Refused: the server refused to add
// this machine, recipe_machine_exists for one). Bind then revokes the session. Bind also returns one when it refused
// the host child's answer, after revoking the session itself. Message is the sentence pb pair shows.
type NotKeptError struct {
	Message string
	Refused bool
}

func (e *NotKeptError) Error() string { return e.Message }

// Deps is what paperboatd gives Run. ControlURL comes from root/install.json only.
type Deps struct {
	ControlURL string
	// Transport is the TLS transport; nil is a fresh transport without a proxy.
	Transport http.RoundTripper
	// Events wakes a refresh (the recipe machine-events topic). Optional.
	Events <-chan struct{}
	// Enroll sends request to the host child's work socket POST /v1/local/recipe/enroll (P2 wires, P3 serves; L9 D2):
	// the host child completes the sign-in with request.Session, pairs this machine, saves request.RecipeKey as is and
	// reports the machine key's public half; it never generates its own. Never log the body, keep the work socket's
	// body limit, and on Windows verify the pipe server's owner is the install SID before sending.
	Enroll func(ctx context.Context, request EnrollRequest) (Enrollment, error)
	// MachineProof runs `pb daemon __userdir machine-proof` as the login user with digest on stdin and returns its
	// stdout (P2 wires it to supervisor.Platform.RunUserDir; the helper calls UserSideMachineProof).
	MachineProof func(ctx context.Context, digest []byte) ([]byte, error)
	// BindOwner records the recipe's account as the machine's owner once the host child enrolled it (paperboatd's
	// bind-owner on Windows; nil where managed SSH needs no owner): pinning another account removes the previous one's
	// managed SSH CAs, so a pairing that fails changes nothing there. The account comes from root's own recipe session.
	// A team's machine that is trusted already stays as it is.
	BindOwner func(ctx context.Context, accountID, machineID, accessToken string) error
	// Interval, EventGap and ProofTimeout override DefaultInterval, DefaultEventGap and DefaultProofTimeout (tests).
	Interval     time.Duration
	EventGap     time.Duration
	ProofTimeout time.Duration

	// Test seams. Production leaves them zero.
	Env        *systemenv.Env
	ManagerFor func(systemenv.Env) systemenv.Manager
	Now        func() time.Time
	Privileged func() bool
	Log        func(msg string, args ...any)
}

// Binding is root/recipe-binding.json.
type Binding struct {
	TokenID           string `json:"token_id"`
	PrivateKey        []byte `json:"recipe_private_key"`
	Machine           []byte `json:"machine_private_key"`
	MachineID         string `json:"machine_id"`
	IdentityPublicKey []byte `json:"identity_public_key"`
}

func (b Binding) keyFile() recipekey.File {
	return recipekey.File{TokenID: b.TokenID, PrivateKey: b.PrivateKey, Machine: b.Machine}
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
	if deps.EventGap <= 0 {
		deps.EventGap = DefaultEventGap
	}
	if deps.ProofTimeout <= 0 {
		deps.ProofTimeout = DefaultProofTimeout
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
func Bind(ctx context.Context, token, name string) error {
	s := active.Load()
	if s == nil {
		if !privileged() {
			return ErrUnavailable
		}
		return ErrNotRunning
	}
	return s.Bind(ctx, token, name)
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
		last := time.Now()
		s.Refresh(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		case <-s.poke:
		case <-s.deps.Events:
			// Events that arrive meanwhile wait in P2's channel; the refresh after the gap covers them.
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(time.Until(last.Add(s.deps.EventGap))):
			case <-s.poke:
			}
		}
	}
}

// Bind validates the token, has the host child enroll the machine from it, then writes the binding (root only,
// 0600): the enrolled machine id and identity key, the token id and the recipe key. Nothing is written when the
// enrollment fails or answers for another token.
func (s *Service) Bind(ctx context.Context, token, name string) error {
	if !s.deps.Privileged() {
		return ErrUnavailable
	}
	token = strings.TrimSpace(token)
	if len(token) > maxToken {
		return ErrInvalidToken
	}
	parsed, err := recipe.ParseToken(token)
	if err != nil {
		return ErrInvalidToken
	}
	if s.deps.Enroll == nil {
		return ErrNotRunning
	}
	key, err := recipekey.New(parsed)
	if err != nil {
		return err
	}
	session, err := s.startSession(ctx, parsed)
	if refused := (*api.APIError)(nil); errors.As(err, &refused) && api.AuthoredRefusal(refused.Status, refused.Code, refused.Details) != nil {
		return &NotKeptError{Message: refused.Error(), Refused: true} // it says itself what to do
	}
	if err != nil {
		return fmt.Errorf("start pairing from the recipe: %w", err)
	}
	enrolled, err := s.deps.Enroll(ctx, EnrollRequest{Session: session.TokenSet, RecipeKey: key, Name: name})
	if err != nil {
		var notKept *NotKeptError
		if !errors.As(err, &notKept) {
			// The host child may hold the session as this computer's sign-in (setup may have reached the server).
			return fmt.Errorf("pair this machine from the recipe: %w", err)
		}
		s.revokeUnbound(ctx, session.RefreshToken)
		if notKept.Refused {
			return notKept // the server's own refusal, as pb pair shows it
		}
		return fmt.Errorf("pair this machine from the recipe: %w", err)
	}
	// An answer root refuses binds nothing, so the session is revoked too: no recipe session stays signed in on a
	// machine root did not bind (AB8). Past these checks the host child's sign-in is kept (the owner and binding
	// steps below): a rerun finds the machine added and only trusts the owner and binds.
	notBound := func(message string) error {
		s.revokeUnbound(ctx, session.RefreshToken)
		return &NotKeptError{Message: message}
	}
	identityKey, err := decodePublicKey(enrolled.IdentityPublicKey)
	if err != nil || enrolled.TokenID != parsed.ID || !validMachineID(enrolled.MachineID) {
		return notBound("pairing from the recipe answered for another recipe or without a machine; the binding was not written")
	}
	machinePublic, err := key.MachinePublic()
	if err != nil {
		return notBound(fmt.Sprintf("read the recipe machine key: %v", err))
	}
	if reported, err := decodeKey(enrolled.MachinePublicKey, hybridkem.PublicKeySize); err != nil || !bytes.Equal(reported, machinePublic) {
		return notBound("pairing from the recipe reported another recipe machine key; the binding was not written")
	}
	if s.deps.BindOwner != nil {
		if err := s.deps.BindOwner(ctx, session.AccountID, enrolled.MachineID, session.AccessToken); err != nil {
			return fmt.Errorf("trust the recipe's account for managed SSH; run the same pb pair again: %w", err)
		}
	}
	binding := Binding{TokenID: key.TokenID, PrivateKey: key.PrivateKey, Machine: key.Machine, MachineID: enrolled.MachineID, IdentityPublicKey: identityKey}
	s.mu.Lock()
	err = saveBinding(binding)
	s.lastHash = ""
	s.mu.Unlock()
	if err != nil {
		return fmt.Errorf("save the recipe binding: %w", err)
	}
	s.Poke()
	return nil
}

// startSession exchanges the token for a recipe session over root's own TLS client (the token's secret never leaves
// this process; only its id and derived auth go to the control plane).
func (s *Service) startSession(ctx context.Context, token recipe.Token) (clientapi.RecipeSession, error) {
	base, client, err := s.controlClient()
	if err != nil {
		return clientapi.RecipeSession{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	host, _ := os.Hostname()
	started, err := api.StartRecipeSession(ctx, base, token, "Recipe on "+firstNonEmpty(host, runtime.GOOS), deviceType(), runtime.GOOS, client)
	if err != nil {
		return clientapi.RecipeSession{}, err
	}
	t := started.TokenSet
	if t.TokenType != "Bearer" || t.AccessToken == "" || t.RefreshToken == "" || t.CLIClientSessionID == "" || t.ExpiresIn <= 0 || t.ExpiresIn > 86400 || t.Enrollment != nil {
		return clientapi.RecipeSession{}, errors.New("the server returned an invalid session for the recipe")
	}
	return started, nil
}

// revoke ends a recipe session nobody keeps, with its own bound: the pairing's deadline may have run out.
// revokeUnbound revokes a recipe session no binding uses; a failure only logs, since the session expires on its own.
func (s *Service) revokeUnbound(ctx context.Context, refreshToken string) {
	base, client, err := s.controlClient()
	if err == nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestTimeout)
		defer cancel()
		err = api.RevokeToken(ctx, base, refreshToken, client)
	}
	if err != nil {
		s.deps.Log("recipe bind: revoking the unused recipe session failed; it expires on its own", "error", err)
	}
}

// controlClient is the control plane's base URL and root's own TLS client for it, which follows no redirect.
func (s *Service) controlClient() (string, *http.Client, error) {
	endpoint, err := endpointURL(s.deps.ControlURL)
	if err != nil {
		return "", nil, err
	}
	client := &http.Client{Transport: s.deps.Transport, Timeout: requestTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return strings.TrimSuffix(endpoint, Path), client, nil
}

// deviceType is how the control plane lists this machine (cmd/pb recipeDeviceType; root has no display).
func deviceType() string {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return "container"
	}
	if runtime.GOOS == "linux" {
		return "server"
	}
	return "desktop"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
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
	answer, final, err := s.fetch(ctx, binding)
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
	if answer.TokenID != binding.TokenID || answer.MachineID != binding.MachineID {
		s.deps.Log("recipe ENV: the answer is for another recipe or machine; nothing changed")
		return
	}
	if len(answer.MachineKey) > 0 {
		rotated, changed, err := recipekey.RotatedKey(binding.keyFile(), answer.MachineKey)
		if err != nil {
			s.deps.Log("recipe ENV: the rotated recipe key does not open with the bound machine key; nothing changed", "error", err)
			return
		}
		if changed {
			binding.PrivateKey = rotated.PrivateKey
			if err := saveBinding(binding); err != nil {
				s.deps.Log("recipe ENV: saving the rotated recipe key failed; nothing changed", "error", err)
				return
			}
		}
	}
	vaults := make([]recipekey.Vault, 0, len(answer.Vaults))
	for _, v := range answer.Vaults {
		vaults = append(vaults, recipekey.Vault{Name: v.Name, KeyEpoch: v.KeyEpoch, Envelope: v.Envelope, Wrapped: v.Wrapped})
	}
	values, err := recipekey.Open(binding.keyFile(), vaults, func(name, value string) bool {
		return envname.Valid(name) && !strings.ContainsRune(value, 0)
	})
	if err != nil {
		s.deps.Log("recipe ENV: the vaults do not open; nothing changed", "error", err)
		return
	}
	env := s.env()
	settable := env.Filter(values)
	if err := withinLimits(env.GOOS, settable); err != nil {
		s.deps.Log("recipe ENV: the recipe's values exceed the limits; nothing changed", "error", err)
		return
	}
	s.apply(env, answer, settable, skipped(values, settable))
}

// skipped are the names the machine scope never takes (PATH, LD_*, Windows' own names, …).
func skipped(all, settable map[string]string) []string {
	var names []string
	for name := range all {
		if _, ok := settable[name]; !ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func (s *Service) apply(env systemenv.Env, answer machineRecipe, values map[string]string, skippedNames []string) {
	manager := s.manager(env)
	want := wantsMachineEnv(answer.Recipe)
	sum := hashValues(want, values)
	if sum == s.lastHash {
		return // unchanged since this service start: no file rewrite, no launchctl/systemctl/registry calls
	}
	if want && len(skippedNames) > 0 {
		s.deps.Log("recipe ENV: these names are never set machine-wide; rename them in the vault", "names", strings.Join(skippedNames, ","))
	}
	record := Applied{TokenID: answer.TokenID, MachineID: answer.MachineID, SHA256: sum, AppliedAt: s.deps.Now().UTC()}
	if want {
		record.Names = sortedNames(values)
	} else {
		record.Declined = true
	}
	// The record goes first: a crash or failure mid-apply still leaves Remove a record of what may be applied.
	if err := saveApplied(record); err != nil {
		s.deps.Log("recipe ENV: recording the apply failed; nothing changed", "error", err)
		s.lastHash = ""
		return
	}
	var err error
	if want {
		_, err = env.Install(values, manager)
	} else {
		_, err = env.Decline(manager)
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
	s.lastHash = "" // whatever happens below, the next normal answer applies again
	if _, ok, err := loadApplied(); err != nil || !ok {
		return err
	}
	env := s.env()
	_, err := env.Remove(s.manager(env))
	if err != nil {
		return fmt.Errorf("remove the recipe ENV (%s): %w", reason, err)
	}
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
	if usermode.Enabled() {         // except its own user's: a container without root has no other scope
		if env.Home = os.Getenv("HOME"); !filepath.IsAbs(env.Home) || filepath.Clean(env.Home) == "/" {
			env.Home = statedir.UserDir() // private to this user; never /etc, which others read
		}
	}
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
}

// fetch reads the recipe. final is set (and the ENV must go) only on the exact final answers.
func (s *Service) fetch(ctx context.Context, binding Binding) (machineRecipe, string, error) {
	endpoint, err := endpointURL(s.deps.ControlURL)
	if err != nil {
		return machineRecipe{}, "", err
	}
	if s.deps.MachineProof == nil {
		return machineRecipe{}, "", errors.New("no machine proof helper")
	}
	operation, err := operationID()
	if err != nil {
		return machineRecipe{}, "", err
	}
	digest, err := json.Marshal(proofRequest{OperationID: operation, Method: http.MethodPost, Path: Path, BodySHA256: bodyHash(requestBody)})
	if err != nil {
		return machineRecipe{}, "", err
	}
	proofCtx, cancelProof := context.WithTimeout(ctx, s.deps.ProofTimeout)
	output, err := s.deps.MachineProof(proofCtx, digest)
	cancelProof()
	if err != nil {
		return machineRecipe{}, "", fmt.Errorf("the login user's machine proof: %w", err)
	}
	signed, err := checkProofOutput(output, binding.IdentityPublicKey, operation, s.deps.Now())
	if err != nil {
		return machineRecipe{}, "", fmt.Errorf("the login user's machine proof: %w", err)
	}
	body := requestBody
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
	if decoder.Decode(&struct{}{}) != io.EOF {
		return machineRecipe{}, "", errors.New("the machine recipe answer is invalid: trailing data")
	}
	return answer, "", nil
}

// finalAnswer is the reason for a removal, or "" when the answer must change nothing.
func finalAnswer(status int, code string) string {
	switch {
	case status == http.StatusNotFound && code == "not_recipe_machine":
		return "this machine was not set up by a recipe"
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

// defaultTransport is the shared control-plane transport policy: its proxy comes from the administrator's
// settings and root's own (service manager) environment, never from the login user.
func defaultTransport() http.RoundTripper { return httptransport.Default() }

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

func withinLimits(goos string, values map[string]string) error {
	limitValue, limitTotal, size := maxValue, maxTotal, func(s string) int { return len(s) }
	if goos == "windows" {
		limitValue, limitTotal = windowsMaxValue, windowsMaxTotal
		size = func(s string) int { return len(utf16.Encode([]rune(s))) + 1 } // "=" or the terminator
	}
	if len(values) > maxNames {
		return fmt.Errorf("%d names (limit %d)", len(values), maxNames)
	}
	total := 0
	for name, value := range values {
		if size(value) > limitValue {
			return fmt.Errorf("%s is %d long (limit %d)", name, size(value), limitValue)
		}
		total += size(name) + size(value)
	}
	if total > limitTotal {
		return fmt.Errorf("%d in all (limit %d)", total, limitTotal)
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
func loadBinding() (Binding, bool, error) {
	data, err := statedir.ReadRootFile(statedir.RecipeBindingFile(), maxBinding)
	if errors.Is(err, os.ErrNotExist) {
		return Binding{}, false, nil
	}
	if err != nil {
		return Binding{}, false, err
	}
	var b Binding
	if err := json.Unmarshal(data, &b); err != nil || !recipe.ValidID(b.TokenID) || len(b.PrivateKey) != hybridkem.PrivateKeySize || len(b.Machine) != hybridkem.PrivateKeySize || !validMachineID(b.MachineID) || len(b.IdentityPublicKey) != ed25519.PublicKeySize {
		return Binding{}, false, errors.New("the recipe binding is damaged or from an older version; an administrator runs pb pair pbr_… again")
	}
	return b, true, nil
}

func saveBinding(b Binding) error {
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	return writeRootFile(statedir.RecipeBindingFile(), data)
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
	return writeRootFile(statedir.SystemEnvAppliedFile(), data)
}

// writeRootFile replaces a file under root/ atomically, 0600, owned by this process (root/SYSTEM in production).
func writeRootFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(path, data, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1})
}
