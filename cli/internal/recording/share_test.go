package recording

import (
	"bytes"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
)

// sharedRecording is a one-segment recording of a team key, its sealed data key as the index carries it, and its file.
func sharedRecording(t *testing.T, team hybridkemtest.Key, id, text string) (keySealed, file []byte) {
	t.Helper()
	dataKey, err := NewDataKey()
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := SealDataKey(team.Public, id, 1, dataKey)
	if err != nil {
		t.Fatal(err)
	}
	file, err = EncodeSegment(SegmentHeader{Recording: id, KeyGeneration: 1, SealedKey: sealed, Final: true}, dataKey, []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return sealed.Bytes(), file
}

// A share's secret opens its own recording and nothing else: not another recording of the same team key, not under
// another recording's id, and what the server stores holds neither the secret, the data key nor the name.
func TestAShareOpensOnlyItsRecording(t *testing.T) {
	team, err := hybridkemtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	const one, two = "rec_one", "rec_two"
	oneKey, oneFile := sharedRecording(t, team, one, "first\n")
	twoKey, twoFile := sharedRecording(t, team, two, "second\n")
	secret, keys, err := NewShare(team.Private, one, 1, oneKey, "deploy box")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := NewShareReader(secret, one, 1, keys.KeySealed)
	if err != nil {
		t.Fatal(err)
	}
	if text, err := reader.Open(oneFile); err != nil || string(text) != "first\n" || !reader.Final() {
		t.Fatalf("the shared recording = %q %v", text, err)
	}
	reader.Close()
	if name, err := OpenShareName(secret, one, 1, keys.NameSealed); err != nil || name != "deploy box" {
		t.Fatalf("name = %q %v", name, err)
	}

	other, _ := NewShareReader(secret, one, 1, keys.KeySealed)
	if _, err := other.Open(twoFile); err == nil {
		t.Fatal("a share opened another recording's segment")
	}
	if _, err := NewShareReader(secret, two, 1, keys.KeySealed); err == nil {
		t.Fatal("a share's key opened under another recording's id")
	}
	if _, err := NewShareReader(secret, one, 1, twoKey); err == nil {
		t.Fatal("a share's secret opened a data key sealed to the team key")
	}
	if _, err := NewShareReader(secret, one, 1, keys.NameSealed); err == nil {
		t.Fatal("a sealed name opened as a key")
	}
	secondSecret, _, err := NewShare(team.Private, two, 1, twoKey, "")
	if err != nil || bytes.Equal(secondSecret, secret) {
		t.Fatalf("two shares have one secret (%v)", err)
	}
	if _, err := NewShareReader(secondSecret, one, 1, keys.KeySealed); err == nil {
		t.Fatal("another share's secret opened this one")
	}

	again, err := OpenShareSecret(team.Private, one, 1, keys.SecretSealed)
	if err != nil || !bytes.Equal(again, secret) {
		t.Fatalf("a key holder cannot read the secret again: %v", err)
	}
	stored := bytes.Join([][]byte{keys.SecretSealed, keys.KeySealed, keys.NameSealed}, nil)
	if bytes.Contains(stored, secret) || bytes.Contains(stored, []byte("deploy box")) {
		t.Fatal("the server would store the secret or the name in the clear")
	}
	if _, _, err := NewShare(team.Private, two, 1, oneKey, ""); err == nil {
		t.Fatal("a data key of one recording was shared as another's")
	}
}

func TestShareNameFallsBackToWhatRan(t *testing.T) {
	long := strings.Repeat("é", MaxName)
	for _, c := range []struct{ name, command, want string }{
		{"deploy box", "uptime", "deploy box"},
		{"", "ls -la\n\x1b[2J  /tmp", "ls -la [2J /tmp"},
		{"", "", ""},
		{"", long, long[:MaxName]},
	} {
		got := ShareName(c.name, c.command)
		if got != c.want || got != "" && !ValidName(got) {
			t.Errorf("ShareName(%q, %.20q) = %q", c.name, c.command, got)
		}
	}
}
