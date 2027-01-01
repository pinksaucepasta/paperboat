package signin

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/protocol/webauthncbor"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin/oidclogintest"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/passkeys"
	"github.com/pinksaucepasta/paperboat/server/internal/passkeys/passkeystest"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
)

// withPasskey gives a person without an authenticator a passkey for the console.
func (s *Service) withPasskey(t *testing.T, ctx context.Context, userID string) *passkeystest.Key {
	t.Helper()
	options, err := s.StartPasskey(ctx, userID, Proof{Password: testPassword})
	if err != nil {
		t.Fatal(err)
	}
	key := passkeystest.New(console)
	if err = s.AddPasskey(ctx, userID, key.Make(options)); err != nil {
		t.Fatal(err)
	}
	return key
}

func (s *Service) passkeySignIn(t *testing.T, ctx context.Context, key *passkeystest.Key) (Outcome, error) {
	t.Helper()
	options, err := s.StartPasskeySignIn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return s.PasskeySignIn(ctx, key.Use(options))
}

func TestAPasskeyIsAddedWithProofAndSignsInForBothFactors(t *testing.T) {
	s, ctx := testService(t)
	id, email := s.account(t, ctx)
	secret, _, _ := s.enroll(t, ctx, Person{UserID: id})
	code, _ := credentials.TOTPCode(secret, time.Now())

	if _, err := s.StartPasskey(ctx, id, Proof{Password: "not the password", Code: code}); !errors.Is(err, ErrWrongCredentials) {
		t.Fatalf("an open session and a wrong password: %v", err)
	}
	if _, err := s.StartPasskey(ctx, id, Proof{Password: testPassword, Code: "000000"}); !errors.Is(err, ErrWrongCode) {
		t.Fatalf("an open session and a wrong code: %v", err)
	}
	options, err := s.StartPasskey(ctx, id, Proof{Password: testPassword, Code: code})
	if err != nil {
		t.Fatal(err)
	}
	key := passkeystest.New(console)
	made := key.Make(options)
	if err = s.AddPasskey(ctx, id, made); err != nil {
		t.Fatal(err)
	}
	if err = s.AddPasskey(ctx, id, made); !errors.Is(err, ErrExpired) {
		t.Fatalf("the same answer twice: %v", err)
	}
	for range 2 {
		out, err := s.passkeySignIn(t, ctx, key)
		if err != nil || out.State != StateSignedIn || out.Session == nil || out.Session.UserID != id {
			t.Fatalf("sign in with the passkey: %+v %v", out, err)
		}
		if out.Passkeys == nil || len(out.Passkeys.Accepted) != 1 || out.Passkeys.Offer != nil {
			t.Fatalf("after it: %+v", out.Passkeys)
		}
	}
	list, err := s.PasskeysOf(ctx, id)
	if err != nil || len(list.Passkeys) != 1 || list.Passkeys[0].LastUsedAt == nil || list.Passkeys[0].Name != "Firefox on Linux" {
		t.Fatalf("list: %+v %v", list, err)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.audit_events WHERE actor_user_id=$1 AND event_type IN ('user.passkey_added')`, id); n != 1 {
		t.Fatalf("%d records of the new passkey", n)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.announcements WHERE audience_value=$1 AND title='A passkey was added to your account'`, id); n != 1 {
		t.Fatalf("%d notices of the new passkey", n)
	}
	// The password still asks for the second factor.
	if out, err := s.PasswordSignIn(ctx, email, testPassword); err != nil || out.State != stepFactor {
		t.Fatalf("the password alone: %+v %v", out, err)
	}
	if err = s.RenamePasskey(ctx, id, list.Passkeys[0].ID, " Laptop "); err != nil {
		t.Fatal(err)
	}
	other, _ := s.account(t, ctx)
	if err = s.RenamePasskey(ctx, other, list.Passkeys[0].ID, "Mine"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("somebody else renames it: %v", err)
	}
	if err = s.RemovePasskey(ctx, other, list.Passkeys[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("somebody else removes it: %v", err)
	}
	if err = s.RemovePasskey(ctx, id, list.Passkeys[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.passkeySignIn(t, ctx, key); !errors.Is(err, ErrPasskeyUnknown) || !errors.Is(err, ErrPasskeyRefused) {
		t.Fatalf("a removed passkey: %v", err)
	}
}

// The browser offers the vault's passkeys at the sign-in too. The answer must not make it forget one.
func TestAPasskeyOfTheVaultIsNotUnknown(t *testing.T) {
	s, ctx := testService(t)
	id, _ := s.account(t, ctx)
	key := s.withPasskey(t, ctx, id)
	if _, err := s.Store.Pool().Exec(ctx, `INSERT INTO paperboat.environment_password_vaults(account_id,generation,document_id,envelope) VALUES($1,1,'sha256:'||repeat('0',64),'x')`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.Pool().Exec(ctx, `INSERT INTO paperboat.environment_vault_passkeys(account_id,credential_id,name,salt,public_key,signature,wrapped_key)
 SELECT user_id,credential_id,'Mac',decode(repeat('00',32),'hex'),'x',decode(repeat('00',64),'hex'),'x' FROM paperboat.sign_in_passkeys WHERE user_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.Pool().Exec(ctx, `DELETE FROM paperboat.sign_in_passkeys WHERE user_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.passkeySignIn(t, ctx, key); !errors.Is(err, ErrPasskeyRefused) || errors.Is(err, ErrPasskeyUnknown) {
		t.Fatal(err)
	}
}

// Somebody whose provider an admin switched off, and who has no password, keeps the last passkey.
func TestTheLastWayToSignInIsNotRemoved(t *testing.T) {
	s, ctx := testService(t)
	id, _ := s.admin(t, ctx)
	s.withPasskey(t, ctx, id)
	if _, err := s.Store.Pool().Exec(ctx, `INSERT INTO paperboat.sign_in_passkeys(credential_id,user_id,name,credential) VALUES('second-'||$1,$1,'Second','{}')`, id); err != nil {
		t.Fatal(err)
	}
	f := oidclogintest.New(t)
	p := s.provider(t, ctx, f, false, true)
	if _, err := s.Store.Pool().Exec(ctx, `UPDATE paperboat.user_credentials SET password_hash=NULL WHERE user_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Store.Pool().Exec(ctx, `INSERT INTO paperboat.user_identities(user_id,provider,provider_subject,email) VALUES($1,'oidc:'||$2,$1,'')`, id, p.ID); err != nil {
		t.Fatal(err)
	}
	provider := func(on bool) {
		if _, err := s.Store.Pool().Exec(ctx, `UPDATE paperboat.sign_in_providers SET enabled=$2 WHERE id=$1`, p.ID, on); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.PasskeysOf(ctx, id)
	if err != nil || len(list.Passkeys) != 2 {
		t.Fatalf("%+v %v", list, err)
	}
	provider(false)
	if err = s.RemovePasskey(ctx, id, list.Passkeys[0].ID); err != nil {
		t.Fatalf("one of two: %v", err)
	}
	if err = s.RemovePasskey(ctx, id, list.Passkeys[1].ID); !errors.Is(err, ErrLastMethod) {
		t.Fatalf("the last way in: %v", err)
	}
	if err = s.Disconnect(ctx, id, p.ID); !errors.Is(err, ErrLastMethod) {
		t.Fatalf("a passkey does not count when a provider goes: %v", err)
	}
	if list, err = s.PasskeysOf(ctx, id); err != nil || len(list.Passkeys) != 1 {
		t.Fatalf("it is gone all the same: %+v %v", list, err)
	}
	provider(true)
	if err = s.RemovePasskey(ctx, id, list.Passkeys[0].ID); err != nil {
		t.Fatalf("with a provider that is on: %v", err)
	}
}

// An RSA key of any size fits into the browser's answer, and each sign-in with it would cost the server that much.
func TestAPasskeyWithAHugeKeyIsRefused(t *testing.T) {
	s, ctx := testService(t)
	id, _ := s.account(t, ctx)
	for bytes, fits := range map[int]bool{8192 / 8: true, 8192/8 + 1: false} {
		options, err := s.StartPasskey(ctx, id, Proof{Password: testPassword})
		if err != nil {
			t.Fatal(err)
		}
		if err = s.AddPasskey(ctx, id, withRSAKey(t, passkeystest.New(console).Make(options), bytes)); (err == nil) != fits || !fits && !errors.Is(err, ErrPasskeyRefused) {
			t.Errorf("a key of %d bytes: %v", bytes, err)
		}
	}
}

// withRSAKey puts an RSA key with a modulus of this size into what the browser answered.
func withRSAKey(t *testing.T, made []byte, modulus int) []byte {
	t.Helper()
	key, err := webauthncbor.Marshal(map[int]any{1: 3, 3: -257, -1: append([]byte{0x80}, make([]byte, modulus-1)...), -2: []byte{1, 0, 1}})
	if err != nil {
		t.Fatal(err)
	}
	var answer map[string]any
	if err = json.Unmarshal(made, &answer); err != nil {
		t.Fatal(err)
	}
	response := answer["response"].(map[string]any)
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(response["attestationObject"].(string), "="))
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]any
	if err = webauthncbor.Unmarshal(raw, &object); err != nil {
		t.Fatal(err)
	}
	const head = 32 + 1 + 4 + 16 + 2 // the site, flags, counter, model and the length of the ID
	data := object["authData"].([]byte)
	object["authData"] = slices.Concat(data[:head+int(binary.BigEndian.Uint16(data[head-2:]))], key)
	object["fmt"], object["attStmt"] = "none", map[string]any{}
	if raw, err = webauthncbor.Marshal(object); err != nil {
		t.Fatal(err)
	}
	response["attestationObject"] = base64.RawURLEncoding.EncodeToString(raw)
	if made, err = json.Marshal(answer); err != nil {
		t.Fatal(err)
	}
	return made
}

func TestAPasskeyThatIsNotRightIsRefused(t *testing.T) {
	s, ctx := testService(t)
	id, _ := s.account(t, ctx)
	key := s.withPasskey(t, ctx, id)
	start := func() any {
		options, err := s.StartPasskeySignIn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return options
	}
	refused := func(what string, response []byte) {
		t.Helper()
		if out, err := s.PasskeySignIn(ctx, response); !errors.Is(err, ErrPasskeyRefused) || out.Session != nil {
			t.Errorf("%s: %+v %v", what, out, err)
		}
	}
	with := func(change func(k *passkeystest.Key)) *passkeystest.Key {
		k := *key
		change(&k)
		return &k
	}
	refused("another origin", with(func(k *passkeystest.Key) { k.Site.Origin = "https://console.example.test.evil.test" }).Use(start()))
	refused("another port", with(func(k *passkeystest.Key) { k.Site.Origin = console + ":8443" }).Use(start()))
	refused("another site", with(func(k *passkeystest.Key) { k.Site.ID = "example.test" }).Use(start()))
	refused("nobody checked the person", with(func(k *passkeystest.Key) { k.Device.Options.UserNotVerified = true }).Use(start()))
	refused("an unknown passkey", with(func(k *passkeystest.Key) { k.Credential = passkeystest.New(console).Credential }).Use(start()))
	refused("the passkey's name with another key", with(func(k *passkeystest.Key) { k.Credential.Key = passkeystest.New(console).Credential.Key }).Use(start()))
	refused("another person's handle", with(func(k *passkeystest.Key) { k.Device.Options.UserHandle = []byte("user_other") }).Use(start()))
	refused("no answer of a browser", []byte(`{"id":"x"}`))

	used := key.Use(start())
	if _, err := s.PasskeySignIn(ctx, used); err != nil {
		t.Fatal(err)
	}
	refused("the same answer twice", used)

	late := start()
	if _, err := s.Store.Pool().Exec(ctx, `UPDATE paperboat.passkey_challenges SET expires_at=now()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	refused("too late", key.Use(late))

	adding, err := s.StartPasskey(ctx, id, Proof{Password: testPassword})
	if err != nil {
		t.Fatal(err)
	}
	refused("what was asked for adding", key.Use(adding))

	if _, err = s.Store.Pool().Exec(ctx, `UPDATE paperboat.users SET status='disabled' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	refused("a disabled account", key.Use(start()))
}

func TestAPasskeyIsAddedOnlyByWhomItWasMadeFor(t *testing.T) {
	s, ctx := testService(t)
	id, _ := s.account(t, ctx)
	other, _ := s.account(t, ctx)
	start := func() any {
		options, err := s.StartPasskey(ctx, id, Proof{Password: testPassword})
		if err != nil {
			t.Fatal(err)
		}
		return options
	}
	if err := s.AddPasskey(ctx, other, passkeystest.New(console).Make(start())); !errors.Is(err, ErrExpired) {
		t.Errorf("somebody else's: %v", err)
	}
	signingIn, err := s.StartPasskeySignIn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	challenge := signingInAsAdding(t, signingIn)
	if err = s.AddPasskey(ctx, id, passkeystest.New(console).Make(challenge)); !errors.Is(err, ErrExpired) {
		t.Errorf("what was asked for signing in: %v", err)
	}
	for what, change := range map[string]func(k *passkeystest.Key){
		"another origin":            func(k *passkeystest.Key) { k.Site.Origin = panel },
		"another site":              func(k *passkeystest.Key) { k.Site.ID = "admin.example.test" },
		"nobody checked the person": func(k *passkeystest.Key) { k.Device.Options.UserNotVerified = true },
	} {
		key := passkeystest.New(console)
		change(key)
		if err := s.AddPasskey(ctx, id, key.Make(start())); !errors.Is(err, ErrPasskeyRefused) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if list, err := s.PasskeysOf(ctx, id); err != nil || len(list.Passkeys) != 0 {
		t.Fatalf("something was added: %+v %v", list, err)
	}
	for range passkeys.Maximum {
		s.withPasskey(t, ctx, id)
	}
	if _, err := s.StartPasskey(ctx, id, Proof{Password: testPassword}); !errors.Is(err, ErrPasskeyLimit) {
		t.Fatalf("one too many: %v", err)
	}
}

// signingInAsAdding has the challenge of a sign-in where the browser expects one for adding.
func signingInAsAdding(t *testing.T, options any) any {
	t.Helper()
	key := passkeystest.New(console)
	return map[string]any{"challenge": key.Challenge(options), "rp": map[string]string{"id": key.Site.ID}, "user": map[string]string{"id": "eA"}}
}

func TestAPasskeyIsOfferedOnceAfterThePassword(t *testing.T) {
	s, ctx := testService(t)
	signIn := func(email string) *passkeys.AfterSignIn {
		t.Helper()
		out, err := s.PasswordSignIn(ctx, email, testPassword)
		if err != nil || out.State != StateSignedIn || out.Passkeys == nil {
			t.Fatalf("sign in: %+v %v", out, err)
		}
		return out.Passkeys
	}
	id, email := s.account(t, ctx)
	if signIn(email).Offer == nil {
		t.Fatal("the first sign-in offers nothing")
	}
	offer := signIn(email).Offer
	if offer == nil {
		t.Fatal("an offer nobody answered is not made again")
	}
	key := passkeystest.New(console)
	if err := s.AddPasskey(ctx, id, key.Make(offer)); err != nil {
		t.Fatalf("the offer asks for no second proof: %v", err)
	}
	if signIn(email).Offer != nil {
		t.Fatal("offered to somebody who has one")
	}
	list, _ := s.PasskeysOf(ctx, id)
	if err := s.RemovePasskey(ctx, id, list.Passkeys[0].ID); err != nil {
		t.Fatal(err)
	}
	if signIn(email).Offer != nil {
		t.Fatal("offered again after it was removed")
	}
	second, secondEmail := s.account(t, ctx)
	if err := s.AnswerPasskeyOffer(ctx, second); err != nil {
		t.Fatal(err)
	}
	if signIn(secondEmail).Offer != nil {
		t.Fatal("offered after Not now")
	}
}

func TestAPasskeyFollowsTheRulesForPasswords(t *testing.T) {
	s, ctx := testService(t)
	id, email := s.account(t, ctx)
	key := s.withPasskey(t, ctx, id)
	options, err := s.StartPasskeySignIn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.set(t, func(r *signinrules.Rules) { r.Password = false })
	if _, err = s.PasskeySignIn(ctx, key.Use(options)); !errors.Is(err, ErrPasswordOff) {
		t.Fatalf("where people sign in through a provider only: %v", err)
	}
	s.set(t, func(r *signinrules.Rules) { r.SignInRanges = []string{"198.51.100.0/24"} })
	if _, err = s.StartPasskeySignIn(ctx); !errors.Is(err, signinrules.ErrAddress) {
		t.Fatalf("from another network: %v", err)
	}
	// Whoever must have an authenticator and has none sets one up first: it is the way back in.
	s.set(t, func(r *signinrules.Rules) { r.SecondFactorRequired = true })
	waits, err := s.passkeySignIn(t, ctx, key)
	if err != nil || waits.State != stepFactorSetup {
		t.Fatalf("without the required authenticator: %+v %v", waits, err)
	}
	if _, _, out := s.enroll(t, ctx, Person{Cookie: waits.Session.Token, CSRF: waits.Session.CSRFToken}); out.Passkeys == nil || len(out.Passkeys.Accepted) != 1 || out.Passkeys.Offer != nil {
		t.Fatalf("the sign-in that the set-up completes: %+v", out.Passkeys)
	}
	s.set(t, func(*signinrules.Rules) {})

	// A new password keeps the passkey, like the providers; the first proof of the address removes it, like them too.
	reset, err := s.ResetLink(ctx, "operator_test", "admin", id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.UseLink(ctx, LinkUse{Token: token(t, reset.URL), Password: testPassword + " 2"}); err != nil {
		t.Fatal(err)
	}
	if out, err := s.passkeySignIn(t, ctx, key); err != nil || out.State != StateSignedIn {
		t.Fatalf("after a new password: %+v %v", out, err)
	}
	if err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		_, err := s.confirmAddressTx(ctx, tx, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.passkeySignIn(t, ctx, key); !errors.Is(err, ErrPasskeyRefused) {
		t.Fatalf("made before %s was proven: %v", email, err)
	}
}

func TestTheConsoleAndTheAdminPanelHaveTheirOwnPasskeys(t *testing.T) {
	s, ctx := testService(t)
	id, operatorID := s.admin(t, ctx)
	person := s.withPasskey(t, ctx, id)
	panelSignIn := func(key *passkeystest.Key) (operatorauth.Session, error) {
		t.Helper()
		options, err := s.Operators.StartPasskeySignIn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return s.Operators.PasskeySignIn(ctx, key.Use(options))
	}
	// A passkey of the panel, put there as the panel does after a sign-in.
	key := passkeystest.New(panel)
	if err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		options, err := s.Operators.Passkeys.StartAddTx(ctx, tx, operatorID, "admin@example.test")
		if err != nil {
			return err
		}
		_, err = s.Operators.Passkeys.AddTx(ctx, tx, operatorID, key.Make(options), "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := panelSignIn(person); !errors.Is(err, passkeys.ErrRefused) {
		t.Fatalf("the console's passkey at the panel: %v", err)
	}
	disguised := *person
	disguised.Site = key.Site
	if _, err := panelSignIn(&disguised); !errors.Is(err, passkeys.ErrRefused) {
		t.Fatalf("the same, saying it is the panel's: %v", err)
	}
	if _, err := s.passkeySignIn(t, ctx, key); !errors.Is(err, ErrPasskeyRefused) {
		t.Fatalf("the panel's passkey at the console: %v", err)
	}
	disguised = *key
	disguised.Site = person.Site
	if _, err := s.passkeySignIn(t, ctx, &disguised); !errors.Is(err, ErrPasskeyRefused) {
		t.Fatalf("the same, saying it is the console's: %v", err)
	}

	// Without an authenticator an admin sets one up first, in both.
	if session, err := panelSignIn(key); err != nil || session.MFA != operatorauth.MFAEnroll {
		t.Fatalf("an admin with only a passkey: %+v %v", session, err)
	}
	if out, err := s.passkeySignIn(t, ctx, person); err != nil || out.State != stepFactorSetup {
		t.Fatalf("and at the console: %+v %v", out, err)
	}
	s.enroll(t, ctx, Person{UserID: id})
	session, err := panelSignIn(key)
	if err != nil || session.MFA != operatorauth.MFAVerified {
		t.Fatalf("an admin with both: %+v %v", session, err)
	}
	if account, err := s.Operators.Authenticate(ctx, session.Token, session.CSRF, true); err != nil || account.ID != operatorID {
		t.Fatalf("the session: %+v %v", account, err)
	}
	if err = s.Operators.AddPasskey(ctx, session.Token, session.CSRF, passkeystest.New(panel).Make(signingInAsAdding(t, map[string]any{"challenge": "bm90IG1hZGUgaGVyZSBhdCBhbGw"})), ""); !errors.Is(err, passkeys.ErrExpired) {
		t.Fatalf("a passkey nobody asked for: %v", err)
	}
	if _, err = s.Operators.StartPasskey(ctx, session.Token, session.CSRF, "not the password", "000000"); !errors.Is(err, operatorauth.ErrMFAInvalid) {
		t.Fatalf("an open session of the panel: %v", err)
	}
	// Another admin resets the authenticator: what was lost may hold the passkey too.
	if err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		return operatorauth.ResetMFATx(ctx, tx, "operator_test", operatorID)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = panelSignIn(key); !errors.Is(err, passkeys.ErrRefused) {
		t.Fatalf("after a reset: %v", err)
	}
	if _, err = s.passkeySignIn(t, ctx, person); !errors.Is(err, ErrPasskeyRefused) {
		t.Fatalf("after a reset, at the console: %v", err)
	}
}

// Whoever has the authenticator that the rules ask for signs in with a passkey; only somebody without one sets it up.
func TestAPasskeySignsInWhereASecondFactorIsRequired(t *testing.T) {
	s, ctx := testService(t)
	admin, _ := s.admin(t, ctx)
	person, _ := s.account(t, ctx)
	for who, id := range map[string]string{"an admin": admin, "with the factor required for everybody": person} {
		key := s.withPasskey(t, ctx, id)
		s.enroll(t, ctx, Person{UserID: id})
		s.set(t, func(r *signinrules.Rules) { r.SecondFactorRequired = id == person })
		if out, err := s.passkeySignIn(t, ctx, key); err != nil || out.State != StateSignedIn {
			t.Errorf("%s: %+v %v", who, out, err)
		}
	}
}

// Passkeys stay after a new password, so the notice about it names them and where to remove one.
func TestTheNoticeOfANewPasswordNamesThePasskeysThatStay(t *testing.T) {
	s, ctx := testService(t)
	const ip = "2001:db8:1111:2222:3333:4444:5555:6666" // the longest address: the bell takes 280 characters
	ctx = audit.WithClient(ctx, audit.Client{IP: ip})
	both, _ := s.admin(t, ctx)
	panel, _ := s.admin(t, ctx)
	console, _ := s.account(t, ctx)
	without, _ := s.account(t, ctx)
	s.withPasskey(t, ctx, both)
	s.withPasskey(t, ctx, console)
	if _, err := s.Store.Pool().Exec(ctx, `INSERT INTO paperboat.sign_in_passkeys(credential_id,operator_id,name,credential) SELECT 'panel-'||id,id,'Panel','{}' FROM paperboat.operator_accounts WHERE user_id IN ($1,$2)`, both, panel); err != nil {
		t.Fatal(err)
	}
	for id, where := range map[string]string{
		both: "under Account and in the admin panel.", panel: "in the admin panel, under My sign-in.", console: "under Account.", without: "",
	} {
		if err := s.ChangePassword(ctx, id, "", Proof{Password: testPassword}, testPassword+" 2"); err != nil {
			t.Fatal(err)
		}
		reset, err := s.ResetLink(ctx, "operator_test", "admin", id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.UseLink(ctx, LinkUse{Token: token(t, reset.URL), Password: testPassword}); err != nil {
			t.Fatal(err)
		}
		if err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return s.OperatorChangedTx(ctx, tx, id) }); err != nil {
			t.Fatal(err)
		}
		for _, title := range []string{"Your password was changed", "A new password was set through a link", "Your password or second factor was changed"} {
			var body string
			if err := s.Store.Pool().QueryRow(ctx, `SELECT body FROM paperboat.announcements WHERE audience_value=$1 AND title=$2`, id, title).Scan(&body); err != nil {
				t.Fatalf("%q: %v", title, err)
			}
			if strings.Contains(body, "Your passkeys still work.") != (where != "") || !strings.Contains(body, where) || !strings.HasSuffix(body, "From "+ip+".") {
				t.Errorf("%q says %q, want %q", title, body, where)
			}
		}
	}
}

// A change that only the admin panel knows is not news for the console: without a mail it stands in the panel's audit log alone.
func TestTheConsoleSaysNothingAboutTheAdminPanel(t *testing.T) {
	s, ctx := testService(t)
	admin, _ := s.admin(t, ctx)
	if err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		return s.Operators.Notice(ctx, tx, admin, "A passkey for the admin panel was added")
	}); err != nil {
		t.Fatal(err)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.announcements WHERE audience_value=$1 AND title LIKE '%admin panel%'`, admin); n != 0 {
		t.Fatalf("the console shows %d notices about the admin panel", n)
	}
}

// A recovery code says that the authenticator is not at hand: no moment to ask for something new.
func TestNoPasskeyIsOfferedAfterARecoveryCode(t *testing.T) {
	s, ctx := testService(t)
	id, email := s.account(t, ctx)
	secret, recovery, _ := s.enroll(t, ctx, Person{UserID: id})
	code, _ := credentials.TOTPCode(secret, time.Now())
	for _, step := range []struct {
		code   string
		offers bool
	}{{recovery[0], false}, {code, true}} {
		waits, err := s.PasswordSignIn(ctx, email, testPassword)
		if err != nil || waits.State != stepFactor {
			t.Fatalf("password: %+v %v", waits, err)
		}
		out, err := s.VerifyFactor(ctx, waits.Session.Token, waits.Session.CSRFToken, step.code)
		if err != nil || out.Passkeys == nil || (out.Passkeys.Offer != nil) != step.offers {
			t.Fatalf("offers %v: %+v %v", step.offers, out.Passkeys, err)
		}
	}
}

// Where admins switched passwords off, the panel takes no passkey, so it neither offers nor makes one.
func TestThePanelMakesNoPasskeyItWouldNotTake(t *testing.T) {
	s, ctx := testService(t)
	id, operatorID := s.admin(t, ctx)
	secret, _, _ := s.enroll(t, ctx, Person{UserID: id})
	code, _ := credentials.TOTPCode(secret, time.Now())
	var session operatorauth.Session
	if err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		session, err = s.Operators.BeginTx(ctx, tx, operatorID, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.set(t, func(r *signinrules.Rules) { r.Password = false })
	verified, err := s.Operators.Verify(ctx, session.Token, session.CSRF, code)
	if err != nil || verified.Passkeys != nil {
		t.Fatalf("after the code: %+v %v", verified.Passkeys, err)
	}
	if _, err = s.Operators.StartPasskey(ctx, verified.Token, verified.CSRF, testPassword, code); !errors.Is(err, operatorauth.ErrPasswordOff) {
		t.Fatalf("adding one: %v", err)
	}
}
