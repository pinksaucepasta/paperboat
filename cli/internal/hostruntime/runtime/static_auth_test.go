package runtime

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
)

type staticClock struct{ now time.Time }

func (c staticClock) Now() time.Time { return c.now }

func signStaticCredential(t *testing.T, private ed25519.PrivateKey, keyID string, claims auth.Claims) string {
	t.Helper()
	header, err := json.Marshal(map[string]string{"alg": "EdDSA", "kid": keyID, "typ": "paperboat-credential+jwt"})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(private, []byte(signingInput)))
}

func TestStaticAuthorizerVerifiesExactFakePeerCredentialPolicies(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 7, 19, 0, 0, 0, 0, time.UTC)
	factory, err := NewCredentialAuthorizer(CredentialAuthConfig{Issuer: "https://control.test", EnvironmentID: "env_test", MachineID: "machine_test", HelperID: "hlp_test", Verifier: auth.Verifier{Keys: staticKeys{keys: map[string]ed25519.PublicKey{"key-1": public}}, Clock: staticClock{now}, ClockSkew: time.Minute, Revocations: staticRevocations{"jti_revoked": true}}})
	if err != nil {
		t.Fatal(err)
	}
	claims := auth.Claims{Issuer: "https://control.test", Audience: "paperboat-machine", Subject: "usr_test", JTI: "jti_valid", IssuedAt: now.Add(-time.Minute).Unix(), ExpiresAt: now.Add(7 * time.Minute).Unix(), Scope: []string{"terminal:operate"}, CredentialClass: "terminal_operation", EnvironmentID: "env_test", MachineID: "machine_test", UserID: "usr_test", CLIClientSessionID: "cli_test", SessionID: "ses_test"}
	authorizer, err := factory(signStaticCredential(t, private, "key-1", claims))
	if err != nil {
		t.Fatal(err)
	}
	authorization, err := authorizer.Authorize(context.Background(), protocol.Frame{Capability: "health.v1"})
	if err != nil || authorization.EnvironmentID != "env_test" || authorization.ClientID != "cli_test" || authorization.SessionID != "ses_test" {
		t.Fatalf("authorization=%#v err=%v", authorization, err)
	}
	for name, mutate := range map[string]func(*auth.Claims){
		"cross_environment": func(value *auth.Claims) { value.EnvironmentID = "env_other" },
		"cross_machine":     func(value *auth.Claims) { value.MachineID = "machine_other" },
		"wrong_scope":       func(value *auth.Claims) { value.Scope = []string{"file:stage"} },
		"revoked":           func(value *auth.Claims) { value.JTI = "jti_revoked" },
		"expired_admission": func(value *auth.Claims) {
			value.ExpiresAt = now.Add(-2 * time.Minute).Unix()
			value.IssuedAt = now.Add(-3 * time.Minute).Unix()
		},
	} {
		t.Run(name, func(t *testing.T) {
			invalid := claims
			invalid.Scope = append([]string(nil), claims.Scope...)
			mutate(&invalid)
			candidate, err := factory(signStaticCredential(t, private, "key-1", invalid))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := candidate.Authorize(context.Background(), protocol.Frame{Capability: "health.v1"}); err == nil {
				t.Fatal("invalid credential accepted")
			}
		})
	}
}

func TestStaticAuthorizerBindsBrowserTerminalCredentialToTerminalOnly(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 7, 19, 0, 0, 0, 0, time.UTC)
	verifier := auth.Verifier{Keys: staticKeys{keys: map[string]ed25519.PublicKey{"key-1": public}}, Clock: staticClock{now}, ClockSkew: time.Minute}
	config := CredentialAuthConfig{Issuer: "https://control.test", EnvironmentID: "env_test", MachineID: "machine_test", HelperID: "hlp_test", Verifier: verifier}
	factory, err := NewBrowserTerminalCredentialAuthorizer(config)
	if err != nil {
		t.Fatal(err)
	}
	claims := auth.Claims{Issuer: "https://control.test", Audience: "paperboat-machine", Subject: "usr_test", JTI: "jti_browser_terminal", IssuedAt: now.Add(-time.Minute).Unix(), ExpiresAt: now.Add(time.Minute).Unix(), Scope: []string{"terminal:control"}, CredentialClass: "browser_terminal_operation", EnvironmentID: "env_test", AccountID: "acc_test", UserID: "usr_test", MachineID: "machine_test", SessionID: "ses_browser", BrowserAttachmentID: "att_browser_test", BrowserPublicKeySHA256: base64.RawURLEncoding.EncodeToString(make([]byte, 32)), ExpectedGeneration: 3, PolicyGeneration: 7}
	token := signStaticCredential(t, private, "key-1", claims)
	authorizer, err := factory(token)
	if err != nil {
		t.Fatal(err)
	}
	got, err := authorizer.Authorize(context.Background(), protocol.Frame{Type: "request", Capability: "terminal.v1"})
	if err != nil || !got.BrowserTerminal || got.TerminalRole != "interactive" || got.ClientID != claims.BrowserAttachmentID || got.SessionID != claims.SessionID || got.TerminalGeneration != uint64(claims.ExpectedGeneration) || got.PolicyGeneration != uint64(claims.PolicyGeneration) {
		t.Fatalf("browser authorization=%#v err=%v", got, err)
	}
	if _, err := authorizer.Authorize(context.Background(), protocol.Frame{Type: "request", Capability: "health.v1"}); err == nil {
		t.Fatal("browser terminal credential authorized health")
	}
	keyAuthorizer, ok := authorizer.(server.BrowserTerminalCredentialKey)
	if !ok {
		t.Fatal("browser authorizer does not expose the verified TLS key binding")
	}
	if pin, channel, err := keyAuthorizer.BrowserTerminalPublicKeySHA256(context.Background()); err != nil || channel != server.BrowserChannelTerminal || pin != claims.BrowserPublicKeySHA256 {
		t.Fatalf("browser client key pin=%q err=%v", pin, err)
	}
	plainFactory, err := NewCredentialAuthorizer(config)
	if err != nil {
		t.Fatal(err)
	}
	plainAuthorizer, err := plainFactory(token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plainAuthorizer.Authorize(context.Background(), protocol.Frame{Type: "request", Capability: "terminal.v1"}); err == nil {
		t.Fatal("plaintext runtime accepted a browser terminal credential")
	}
	for name, mutate := range map[string]func(*auth.Claims){
		"missing_attachment":        func(value *auth.Claims) { value.BrowserAttachmentID = "" },
		"missing_generation":        func(value *auth.Claims) { value.ExpectedGeneration = 0 },
		"missing_policy_generation": func(value *auth.Claims) { value.PolicyGeneration = 0 },
		"missing_browser_key":       func(value *auth.Claims) { value.BrowserPublicKeySHA256 = "" },
		"multiple_scopes":           func(value *auth.Claims) { value.Scope = []string{"terminal:view", "terminal:control"} },
	} {
		t.Run(name, func(t *testing.T) {
			invalid := claims
			invalid.Scope = append([]string(nil), claims.Scope...)
			mutate(&invalid)
			candidate, factoryErr := factory(signStaticCredential(t, private, "key-1", invalid))
			if factoryErr != nil {
				t.Fatal(factoryErr)
			}
			if _, verifyErr := candidate.Authorize(context.Background(), protocol.Frame{Type: "request", Capability: "terminal.v1"}); verifyErr == nil {
				t.Fatal("invalid browser credential accepted")
			}
		})
	}
}

func TestStaticAuthorizerMapsConfigAssignmentOnlyAfterMachineVerification(t *testing.T) {
	public, private, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Now().UTC()
	factory, err := NewCredentialAuthorizer(CredentialAuthConfig{Issuer: "https://control.test", EnvironmentID: "env_test", MachineID: "machine_test", HelperID: "hlp_test", Verifier: auth.Verifier{Keys: staticKeys{keys: map[string]ed25519.PublicKey{"key-1": public}}, Clock: staticClock{now}, ClockSkew: time.Minute}})
	if err != nil {
		t.Fatal(err)
	}
	claims := auth.Claims{Issuer: "https://control.test", Audience: "paperboat-machine", Subject: "machine_test", JTI: "jti_config", IssuedAt: now.Add(-time.Minute).Unix(), ExpiresAt: now.Add(time.Minute).Unix(), Scope: []string{"config:pull", "config:apply", "config:report"}, CredentialClass: "config_sync", EnvironmentID: "env_test", MachineID: "machine_test", InstallationGeneration: 1, AssignmentID: "asn_test", WarningRevision: "warning_1"}
	authorizer, _ := factory(signStaticCredential(t, private, "key-1", claims))
	authorization, err := authorizer.Authorize(context.Background(), protocol.Frame{Capability: "config.apply.v1"})
	if err != nil || authorization.ResourceID != "asn_test" {
		t.Fatalf("authorization=%#v err=%v", authorization, err)
	}
	claims.MachineID = "machine_other"
	authorizer, _ = factory(signStaticCredential(t, private, "key-1", claims))
	if _, err := authorizer.Authorize(context.Background(), protocol.Frame{Capability: "config.apply.v1"}); err == nil {
		t.Fatal("wrong machine accepted")
	}
}

func TestStaticAuthorizerExecRequiresExactExecCredentialAndOperation(t *testing.T) {
	public, private, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Now().UTC()
	factory, err := NewCredentialAuthorizer(CredentialAuthConfig{Issuer: "https://control.test", EnvironmentID: "env_test", MachineID: "machine_test", HelperID: "hlp_test", Verifier: auth.Verifier{Keys: staticKeys{keys: map[string]ed25519.PublicKey{"key-1": public}}, Clock: staticClock{now}, ClockSkew: time.Minute}})
	if err != nil {
		t.Fatal(err)
	}
	claims := auth.Claims{Issuer: "https://control.test", Audience: "paperboat-machine", Subject: "usr_test", JTI: "jti_exec", IssuedAt: now.Add(-time.Minute).Unix(), ExpiresAt: now.Add(time.Minute).Unix(), Scope: []string{"exec:operate"}, CredentialClass: "exec_operation", EnvironmentID: "env_test", MachineID: "machine_test", UserID: "usr_test", CLIClientSessionID: "cli_test", OperationID: "operation_exec_1"}
	authorizer, _ := factory(signStaticCredential(t, private, "key-1", claims))
	if _, err := authorizer.Authorize(context.Background(), protocol.Frame{Capability: "exec.v1", OperationID: "operation_exec_1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := authorizer.Authorize(context.Background(), protocol.Frame{Capability: "exec.v1", OperationID: "operation_exec_2"}); err == nil {
		t.Fatal("cross-operation credential accepted")
	}
	if _, err := authorizer.Authorize(context.Background(), protocol.Frame{Capability: "terminal.v1", OperationID: "operation_exec_1"}); err == nil {
		t.Fatal("exec credential accepted for terminal")
	}
	claims.Scope, claims.CredentialClass, claims.SessionID = []string{"terminal:operate"}, "terminal_operation", "ses_test"
	authorizer, _ = factory(signStaticCredential(t, private, "key-1", claims))
	if _, err := authorizer.Authorize(context.Background(), protocol.Frame{Capability: "exec.v1", OperationID: "operation_exec_1"}); err == nil {
		t.Fatal("terminal credential accepted for exec")
	}
}

func TestStaticAuthorizerSSHRequiresExactSSHCredentialAndOperation(t *testing.T) {
	public, private, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Now().UTC()
	factory, err := NewCredentialAuthorizer(CredentialAuthConfig{Issuer: "https://control.test", EnvironmentID: "env_test", MachineID: "machine_test", HelperID: "hlp_test", Verifier: auth.Verifier{Keys: staticKeys{keys: map[string]ed25519.PublicKey{"key-1": public}}, Clock: staticClock{now}, ClockSkew: time.Minute}})
	if err != nil {
		t.Fatal(err)
	}
	claims := auth.Claims{Issuer: "https://control.test", Audience: "paperboat-machine", Subject: "usr_test", JTI: "jti_ssh", IssuedAt: now.Add(-time.Minute).Unix(), ExpiresAt: now.Add(time.Minute).Unix(), Scope: []string{"ssh:operate"}, CredentialClass: "ssh_operation", EnvironmentID: "env_test", MachineID: "machine_test", UserID: "usr_test", CLIClientSessionID: "cli_test", OperationID: "operation_ssh_1"}
	authorizer, _ := factory(signStaticCredential(t, private, "key-1", claims))
	if _, err := authorizer.Authorize(context.Background(), protocol.Frame{Capability: "ssh.v1", OperationID: "operation_ssh_1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := authorizer.Authorize(context.Background(), protocol.Frame{Capability: "ssh.v1", OperationID: "operation_ssh_2"}); err == nil {
		t.Fatal("cross-operation credential accepted")
	}
	if _, err := authorizer.Authorize(context.Background(), protocol.Frame{Capability: "exec.v1", OperationID: "operation_ssh_1"}); err == nil {
		t.Fatal("ssh credential accepted for exec")
	}
	claims.Scope, claims.CredentialClass = []string{"exec:operate"}, "exec_operation"
	authorizer, _ = factory(signStaticCredential(t, private, "key-1", claims))
	if _, err := authorizer.Authorize(context.Background(), protocol.Frame{Capability: "ssh.v1", OperationID: "operation_ssh_1"}); err == nil {
		t.Fatal("exec credential accepted for ssh")
	}
}

func TestStaticAuthorizerRejectsInvalidConfiguration(t *testing.T) {
	if _, err := NewCredentialAuthorizer(CredentialAuthConfig{}); !errors.Is(err, ErrStaticAuthInvalid) {
		t.Fatalf("err=%v", err)
	}
}

func TestBrowserFileTransferAuthorizationIsOwnerAndBrowserTransportOnly(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 7, 19, 0, 0, 0, 0, time.UTC)
	verifier := auth.Verifier{Keys: staticKeys{keys: map[string]ed25519.PublicKey{"key-1": public}}, Clock: staticClock{now}, ClockSkew: time.Minute}
	config := CredentialAuthConfig{Issuer: "https://control.test", EnvironmentID: "env_test", MachineID: "machine_test", HelperID: "hlp_test", Verifier: verifier}
	browserFactory, err := NewBrowserTerminalCredentialAuthorizer(config)
	if err != nil {
		t.Fatal(err)
	}
	plainFactory, err := NewCredentialAuthorizer(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"terminal:operate", "terminal:view", "terminal:control"} {
		t.Run(scope, func(t *testing.T) {
			claims := auth.Claims{Issuer: config.Issuer, Audience: "paperboat-machine", Subject: "owner", JTI: "jti_browser_file", IssuedAt: now.Add(-time.Minute).Unix(), ExpiresAt: now.Add(time.Minute).Unix(), Scope: []string{scope}, CredentialClass: "browser_terminal_operation", EnvironmentID: config.EnvironmentID, AccountID: "owner", UserID: "owner", MachineID: config.MachineID, SessionID: "ses_browser", BrowserAttachmentID: "att_browser", BrowserPublicKeySHA256: base64.RawURLEncoding.EncodeToString(make([]byte, 32)), ExpectedGeneration: 3, PolicyGeneration: 7}
			token := signStaticCredential(t, private, "key-1", claims)
			browser, err := browserFactory(token)
			if err != nil {
				t.Fatal(err)
			}
			_, err = browser.Authorize(context.Background(), protocol.Frame{Type: "request", Capability: "file-transfer.v1"})
			if (err == nil) != (scope == "terminal:operate") {
				t.Fatalf("scope %s accepted=%v", scope, err == nil)
			}
			plain, err := plainFactory(token)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = plain.Authorize(context.Background(), protocol.Frame{Type: "request", Capability: "file-transfer.v1"}); err == nil {
				t.Fatal("plain transport accepted browser file grant")
			}
		})
	}
}

func TestStaticAuthorizerBindsBrowserInspectorCredentialToInspectorOnly(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC)
	verifier := auth.Verifier{Keys: staticKeys{keys: map[string]ed25519.PublicKey{"key-1": public}}, Clock: staticClock{now}, ClockSkew: time.Minute}
	config := CredentialAuthConfig{Issuer: "https://control.test", EnvironmentID: "env_test", MachineID: "machine_test", HelperID: "hlp_test", Verifier: verifier}
	factory, err := NewBrowserTerminalCredentialAuthorizer(config)
	if err != nil {
		t.Fatal(err)
	}
	claims := auth.Claims{Issuer: "https://control.test", Audience: "paperboat-machine", Subject: "usr_test", JTI: "jti_browser_inspector", IssuedAt: now.Add(-time.Minute).Unix(), ExpiresAt: now.Add(time.Minute).Unix(), Scope: []string{"inspector:use"}, CredentialClass: "browser_inspector_operation", EnvironmentID: "env_test", AccountID: "usr_test", UserID: "usr_test", MachineID: "machine_test", BrowserAttachmentID: "att_inspector_test", BrowserPublicKeySHA256: base64.RawURLEncoding.EncodeToString(make([]byte, 32))}
	authorizer, err := factory(signStaticCredential(t, private, "key-1", claims))
	if err != nil {
		t.Fatal(err)
	}
	keyAuthorizer := authorizer.(server.BrowserTerminalCredentialKey)
	if pin, channel, err := keyAuthorizer.BrowserTerminalPublicKeySHA256(context.Background()); err != nil || channel != server.BrowserChannelInspector || pin != claims.BrowserPublicKeySHA256 {
		t.Fatalf("inspector pin=%q channel=%v err=%v", pin, channel, err)
	}
	got, err := authorizer.Authorize(context.Background(), protocol.Frame{Type: "request", Capability: "inspector.v1"})
	if err != nil || !got.BrowserInspector || got.BrowserTerminal || got.UserID != "usr_test" || got.ClientID != claims.BrowserAttachmentID || got.SessionID != "" {
		t.Fatalf("inspector authorization=%#v err=%v", got, err)
	}
	for _, frame := range []protocol.Frame{{Type: "request", Capability: "terminal.v1"}, {Type: "request", Capability: "file-transfer.v1"}, {Type: "ack"}, {Type: "detach"}, {Type: "request", Capability: "health.v1"}, {Type: "request", Capability: server.BrowserAdmissionCapability}} {
		if _, err := authorizer.Authorize(context.Background(), frame); err == nil {
			t.Fatalf("inspector credential authorized %+v", frame)
		}
	}
	plainFactory, err := NewCredentialAuthorizer(config)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := plainFactory(signStaticCredential(t, private, "key-1", claims))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plain.Authorize(context.Background(), protocol.Frame{Type: "request", Capability: "inspector.v1"}); err == nil {
		t.Fatal("plaintext runtime accepted a browser inspector credential")
	}
	for name, mutate := range map[string]func(*auth.Claims){
		"missing_attachment":  func(value *auth.Claims) { value.BrowserAttachmentID = "" },
		"missing_browser_key": func(value *auth.Claims) { value.BrowserPublicKeySHA256 = "" },
		"terminal_session":    func(value *auth.Claims) { value.SessionID = "ses_x" },
		"generation":          func(value *auth.Claims) { value.ExpectedGeneration = 1 },
		"account_mismatch":    func(value *auth.Claims) { value.AccountID = "usr_other" },
		"terminal_scope":      func(value *auth.Claims) { value.Scope = []string{"terminal:operate"} },
	} {
		t.Run(name, func(t *testing.T) {
			invalid := claims
			mutate(&invalid)
			candidate, err := factory(signStaticCredential(t, private, "key-1", invalid))
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := candidate.(server.BrowserTerminalCredentialKey).BrowserTerminalPublicKeySHA256(context.Background()); err == nil {
				t.Fatal("invalid inspector credential admitted")
			}
			if _, err := candidate.Authorize(context.Background(), protocol.Frame{Type: "request", Capability: "inspector.v1"}); err == nil {
				t.Fatal("invalid inspector credential authorized")
			}
		})
	}
}

func TestStaticAuthorizerKeepsBrowserTerminalCredentialOffInspector(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC)
	verifier := auth.Verifier{Keys: staticKeys{keys: map[string]ed25519.PublicKey{"key-1": public}}, Clock: staticClock{now}, ClockSkew: time.Minute}
	factory, err := NewBrowserTerminalCredentialAuthorizer(CredentialAuthConfig{Issuer: "https://control.test", EnvironmentID: "env_test", MachineID: "machine_test", HelperID: "hlp_test", Verifier: verifier})
	if err != nil {
		t.Fatal(err)
	}
	claims := auth.Claims{Issuer: "https://control.test", Audience: "paperboat-machine", Subject: "usr_test", JTI: "jti_browser_terminal", IssuedAt: now.Add(-time.Minute).Unix(), ExpiresAt: now.Add(time.Minute).Unix(), Scope: []string{"terminal:operate"}, CredentialClass: "browser_terminal_operation", EnvironmentID: "env_test", AccountID: "usr_test", UserID: "usr_test", MachineID: "machine_test", SessionID: "ses_browser", BrowserAttachmentID: "att_browser_test", BrowserPublicKeySHA256: base64.RawURLEncoding.EncodeToString(make([]byte, 32)), ExpectedGeneration: 3, PolicyGeneration: 7}
	authorizer, err := factory(signStaticCredential(t, private, "key-1", claims))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authorizer.Authorize(context.Background(), protocol.Frame{Type: "request", Capability: "inspector.v1"}); err == nil {
		t.Fatal("browser terminal credential reached inspector.v1")
	}
}

// A native send carries no edge host the receiver could match: the receiver admits it only on a signed file_transfer
// credential naming this machine.
func TestStaticAuthorizerFileTransferBindsThisMachineAndSignature(t *testing.T) {
	public, private, _ := ed25519.GenerateKey(rand.Reader)
	_, otherPrivate, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Unix(1_700_000_000, 0)
	factory, err := NewCredentialAuthorizer(CredentialAuthConfig{Issuer: "https://control.test", EnvironmentID: "env_test", MachineID: "machine_test", HelperID: "hlp_test", Verifier: auth.Verifier{Keys: staticKeys{keys: map[string]ed25519.PublicKey{"key-1": public}}, Clock: staticClock{now}, ClockSkew: time.Minute}})
	if err != nil {
		t.Fatal(err)
	}
	claims := auth.Claims{Issuer: "https://control.test", Audience: "paperboat-machine", Subject: "usr_test", JTI: "jti_file", IssuedAt: now.Add(-time.Minute).Unix(), ExpiresAt: now.Add(time.Minute).Unix(), Scope: []string{"file:transfer"}, CredentialClass: "file_transfer", EnvironmentID: "env_test", MachineID: "machine_test", SourceMachineID: "machine_source", UserID: "usr_test", CLIClientSessionID: "cli_test", TransferMode: "automatic", MaxBytes: 10}
	admits := func(token string) bool {
		authorizer, err := factory(token)
		if err != nil {
			return false
		}
		_, err = authorizer.Authorize(context.Background(), protocol.Frame{Capability: "file-transfer.v1"})
		return err == nil
	}
	if !admits(signStaticCredential(t, private, "key-1", claims)) {
		t.Fatal("valid file_transfer credential refused")
	}
	other := claims
	other.MachineID = "machine_other"
	if admits(signStaticCredential(t, private, "key-1", other)) {
		t.Fatal("credential for another machine admitted")
	}
	if admits(signStaticCredential(t, otherPrivate, "key-1", claims)) {
		t.Fatal("credential with a bad signature admitted")
	}
}
