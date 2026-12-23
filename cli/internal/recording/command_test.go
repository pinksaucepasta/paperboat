package recording

import (
	"bytes"
	"strings"
	"testing"

	wire "github.com/pinksaucepasta/paperboat/shared/recording"
)

func TestSealCommandRoundTrip(t *testing.T) {
	team := teamKey(t)
	line := CommandLine([]string{"sh", "-c", "echo 'hi' > out.txt", "plain-word_1"})
	if line != `sh -c 'echo '\''hi'\'' > out.txt' plain-word_1` {
		t.Fatalf("command line = %q", line)
	}
	sealed, err := SealCommand(team.PublicKey().Bytes(), "rec_1", 2, line)
	if err != nil || len(sealed) > wire.MaxCommandSealedBytes || strings.Contains(string(sealed), "echo") {
		t.Fatalf("seal: %d bytes, %v", len(sealed), err)
	}
	opened, err := OpenCommand(team.Bytes(), "rec_1", 2, sealed)
	if err != nil || opened != line {
		t.Fatalf("open = %q, %v", opened, err)
	}
	long := CommandLine([]string{strings.Repeat("é", 600)})
	sealed, err = SealCommand(team.PublicKey().Bytes(), "rec_1", 2, long)
	if len(long) > MaxCommand || err != nil || len(sealed) > wire.MaxCommandSealedBytes {
		t.Fatalf("a long command: %d bytes line, %d sealed, %v", len(long), len(sealed), err)
	}
	if opened, err := OpenCommand(team.Bytes(), "rec_1", 2, sealed); err != nil || opened != long {
		t.Fatalf("a long command did not open: %v", err)
	}
	if _, err := SealCommand(team.PublicKey().Bytes(), "rec_1", 2, strings.Repeat("a", MaxCommand+1)); err == nil {
		t.Fatal("a command over the bound was sealed")
	}
}

func TestOpenCommandRefusesAnotherRecordingOrGeneration(t *testing.T) {
	team := teamKey(t)
	sealed, err := SealCommand(team.PublicKey().Bytes(), "rec_1", 2, "ls -la")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id         string
		generation int64
	}{{"rec_2", 2}, {"rec_1", 3}} {
		if _, err := OpenCommand(team.Bytes(), c.id, c.generation, sealed); err == nil {
			t.Fatalf("opened under %s/%d", c.id, c.generation)
		}
	}
	if _, err := OpenCommand(teamKey(t).Bytes(), "rec_1", 2, sealed); err == nil {
		t.Fatal("another key opened it")
	}
}

func TestOpenCommandRefusesTampering(t *testing.T) {
	team := teamKey(t)
	sealed, err := SealCommand(team.PublicKey().Bytes(), "rec_1", 2, "ls -la")
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []int{0, encapsulatedKey, len(sealed) - 1} {
		changed := append([]byte(nil), sealed...)
		changed[at] ^= 1
		if _, err := OpenCommand(team.Bytes(), "rec_1", 2, changed); err == nil {
			t.Fatalf("opened with byte %d changed", at)
		}
	}
	if _, err := OpenCommand(team.Bytes(), "rec_1", 2, sealed[:len(sealed)-1]); err == nil {
		t.Fatal("opened a truncated command")
	}
}

func TestNameAndDataKeyAreSealedApart(t *testing.T) {
	team := teamKey(t)
	public, err := PublicKey(team.Bytes())
	if err != nil || !bytes.Equal(public, team.PublicKey().Bytes()) {
		t.Fatalf("public key: %v", err)
	}
	sealed, err := SealName(public, "rec_1", 2, "東京 build")
	if err != nil || len(sealed) > wire.MaxNameSealedBytes || strings.Contains(string(sealed), "build") {
		t.Fatalf("seal: %d bytes, %v", len(sealed), err)
	}
	if name, err := OpenName(team.Bytes(), "rec_1", 2, sealed); err != nil || name != "東京 build" {
		t.Fatalf("open = %q, %v", name, err)
	}
	if _, err := OpenCommand(team.Bytes(), "rec_1", 2, sealed); err == nil {
		t.Fatal("a name opened as a command")
	}
	if _, err := OpenName(team.Bytes(), "rec_2", 2, sealed); err == nil {
		t.Fatal("a name opened under another recording")
	}
	for _, bad := range []string{"", " lead", "esc\x1b[31m", "nl\nx", "bidi\u202e", strings.Repeat("a", MaxName+1), "\xff"} {
		if _, err := SealName(public, "rec_1", 2, bad); err == nil {
			t.Errorf("sealed the name %q", bad)
		}
	}
	key, _ := NewDataKey()
	one, err := SealDataKey(public, "rec_1", 2, key)
	if err != nil || len(one.Bytes()) != wire.KeySealedBytes {
		t.Fatalf("sealed data key: %d bytes, %v", len(one.Bytes()), err)
	}
	parsed, err := ParseSealedKey(one.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if opened, err := OpenDataKey(team.Bytes(), "rec_1", 2, parsed); err != nil || !bytes.Equal(opened, key) {
		t.Fatalf("the reported data key does not open: %v", err)
	}
}
