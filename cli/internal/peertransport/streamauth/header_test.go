package streamauth

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestHeaderCanonicalRoundTrip(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	header, err := New("operation_1", "exec", "native-control", "signed.credential.value", now.Add(time.Minute), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := header.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(encoded, now)
	if err != nil || parsed != header {
		t.Fatalf("parsed=%+v err=%v", parsed, err)
	}
}

func TestHeaderRejectsExpiredTrailingOtherVersionAndOversizedInput(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	header, _ := New("operation_1", "exec", "native-control", "credential", now.Add(time.Minute), 1)
	encoded, _ := header.MarshalBinary()
	for _, invalid := range [][]byte{
		append(append([]byte(nil), encoded...), []byte(`{}`)...),
		bytes.Replace(encoded, []byte(`"version":1`), []byte(`"version":2`), 1),
		bytes.Replace(encoded, []byte(`"version":1`), []byte(`"version":1,"credential":"other"`), 1),
		bytes.Repeat([]byte{'x'}, MaximumHeaderSize+1),
	} {
		if _, err := Parse(invalid, now); err == nil {
			t.Fatalf("accepted %q", invalid[:min(len(invalid), 64)])
		}
	}
	// A header from a newer client (an added field) is read: the host must keep serving later clients.
	if parsed, err := Parse(bytes.Replace(encoded, []byte(`"version":1`), []byte(`"version":1,"later":1`), 1), now); err != nil || parsed != header {
		t.Fatalf("newer client header: %+v %v", parsed, err)
	}
	header.DeadlineUnix = now.Unix()
	expired, _ := header.MarshalBinary()
	// A passed deadline is named apart from a malformed header, so the host logs why it refused (F21-02).
	// It still says what it was for: the host's flow log names the consumer of a late stream.
	if parsed, err := Parse(expired, now); !errors.Is(err, ErrExpired) || parsed != header {
		t.Fatalf("expired header = %+v, %v, want the header and ErrExpired", parsed, err)
	}
}

func TestNativePrivateHeaderRequiresBoundedCanonicalTarget(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	target := []byte(`{"schema":"paperboat.native-private-target/v1"}`)
	header, err := NewNativePrivate("operation_private", "private_tcp", "stream_private", "credential", now.Add(time.Minute), 1024, target)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := header.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(encoded, now)
	if err != nil || parsed.Target != string(target) {
		t.Fatalf("parsed=%+v err=%v", parsed, err)
	}
	header.Target = ""
	if header.Validate(now) == nil {
		t.Fatal("private stream without target accepted")
	}
	normal, _ := New("operation_terminal", "terminal", "stream_terminal", "credential", now.Add(time.Minute), 1024)
	normal.Target = string(target)
	if normal.Validate(now) == nil {
		t.Fatal("non-private stream with target accepted")
	}
}

// An offline header carries no credential and names only a session the host may start without
// Paperboat; an online header must carry its credential.
func TestOfflineHeaderCarriesNoCredentialAndOnlySessionConsumers(t *testing.T) {
	deadline := time.Now().Add(time.Minute)
	for _, consumer := range []string{"terminal", "exec", "ssh"} {
		header, err := NewOffline("op_1", consumer, "stream_1", deadline, 1<<20)
		if err != nil {
			t.Fatalf("%s: %v", consumer, err)
		}
		encoded, err := header.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := Parse(encoded, time.Now())
		if err != nil || !parsed.Offline || parsed.Credential != "" {
			t.Fatalf("%s: parsed %+v, %v", consumer, parsed, err)
		}
	}
	for _, consumer := range []string{"file_transfer", "private_tcp", "config_compare", "inspector"} {
		if _, err := NewOffline("op_1", consumer, "stream_1", deadline, 1<<20); err == nil {
			t.Fatalf("an offline %s header was accepted", consumer)
		}
	}
	withCredential := Header{Version: Version, OperationID: "op", Consumer: "exec", StreamID: "s", Credential: "token", DeadlineUnix: deadline.Unix(), MaximumBytes: 1, Offline: true}
	if withCredential.Validate(time.Time{}) == nil {
		t.Fatal("an offline header with a credential was accepted")
	}
	if _, err := New("op", "exec", "s", "", deadline, 1); err == nil {
		t.Fatal("an online header without a credential was accepted")
	}
}

func TestResumeHeaderIsTerminalOnlyAndCarriesNoCredential(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	header, err := NewResume("ses_1", "stream_1", "access_1", now.Add(time.Minute), 1024)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := header.MarshalBinary()
	if parsed, err := Parse(encoded, now); err != nil || parsed != header {
		t.Fatalf("parsed=%+v err=%v", parsed, err)
	}
	for _, invalid := range []func(*Header){
		func(h *Header) { h.Credential = "credential" },
		func(h *Header) { h.Consumer = "exec" },
		func(h *Header) { h.Offline = true },
	} {
		value := header
		invalid(&value)
		if value.Validate(now) == nil {
			t.Fatalf("accepted %+v", value)
		}
	}
}

// The OS user an ssh stream logs in as rides in the header so the host can check it before sshd does.
func TestSSHHeaderCarriesAPortableLoginUserAndOnlyForSSH(t *testing.T) {
	deadline := time.Now().Add(time.Minute)
	header, err := New("operation_1", "ssh", "stream_1", "credential", deadline, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	header.LoginUser = "macuser"
	encoded, err := header.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(encoded, time.Time{})
	if err != nil || parsed.LoginUser != "macuser" {
		t.Fatalf("round trip: %+v %v", parsed, err)
	}
	for _, user := range []string{"-oProxyCommand=x", ".hidden", "a b", "a/b", "a\nb", strings.Repeat("a", 65)} {
		header.LoginUser = user
		if _, err := header.MarshalBinary(); err == nil {
			t.Errorf("login user %q was accepted", user)
		}
	}
	header.LoginUser, header.Consumer = "macuser", "terminal"
	if _, err := header.MarshalBinary(); err == nil {
		t.Error("a terminal stream carried a login user")
	}
}

// The workspace an offline launch asks its ENV layers from round-trips and is a valid selector only on an offline header.
func TestOfflineHeaderWorkspaceRoundTripsAndIsValidated(t *testing.T) {
	deadline := time.Now().Add(time.Minute)
	header, err := NewOffline("op_1", "exec", "stream_1", deadline, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	header.Workspace = "team-a"
	encoded, err := header.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	if parsed, err := Parse(encoded, time.Now()); err != nil || parsed.Workspace != "team-a" {
		t.Fatalf("parsed %+v, %v", parsed, err)
	}
	for _, bad := range []string{"Team A", "-team", "team/../x", strings.Repeat("a", 64)} {
		header.Workspace = bad
		if _, err := header.MarshalBinary(); err == nil {
			t.Fatalf("workspace %q was accepted", bad)
		}
	}
	online, err := New("op", "exec", "s", "token", deadline, 1)
	if err != nil {
		t.Fatal(err)
	}
	online.Workspace = "team-a"
	if online.Validate(time.Time{}) == nil {
		t.Fatal("an online header carried a workspace")
	}
}
