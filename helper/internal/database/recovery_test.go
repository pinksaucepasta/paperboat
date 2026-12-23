package database

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func testKey(t *testing.T) (RecoveryKey, MachineKeys) {
	t.Helper()
	key, err := NewRecoveryKey()
	if err != nil {
		t.Fatal(err)
	}
	machine, err := key.MachineKeys()
	if err != nil {
		t.Fatal(err)
	}
	return key, machine
}

func TestARecoveryKeyIsReadHoweverItIsTyped(t *testing.T) {
	key, _ := testKey(t)
	text := key.Text()
	for _, typed := range []string{text, strings.ToUpper(text), strings.ReplaceAll(text, "-", " "), " " + strings.ReplaceAll(text, "-", "") + "\n"} {
		if got, err := ParseRecoveryKey(typed); err != nil || got != key {
			t.Errorf("a way of typing the key was refused: %v", err)
		}
	}
	last := text[len(text)-1]
	other := byte('a')
	if last == other {
		other = 'b'
	}
	for name, typed := range map[string]string{
		"empty": "", "one wrong letter": text[:len(text)-1] + string(other), "cut short": text[:len(text)-2],
		"no prefix": strings.TrimPrefix(text, recoveryKeyPrefix), "too long": text + "aaaaaaaa",
	} {
		if _, err := ParseRecoveryKey(typed); !errors.Is(err, ErrRecoveryKey) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The text a person keeps must open their backups for good, so the derivation may never change.
func TestTheRecoveryKeyDerivationIsFixed(t *testing.T) {
	var key RecoveryKey
	for i := range key.seed {
		key.seed[i] = byte(i)
	}
	again, err := ParseRecoveryKey(key.Text())
	if err != nil {
		t.Fatal(err)
	}
	a, err := key.MachineKeys()
	if err != nil {
		t.Fatal(err)
	}
	b, err := again.MachineKeys()
	if err != nil || a.BackupPassphrase != b.BackupPassphrase || string(a.LockPublic) != string(b.LockPublic) {
		t.Fatal("the same key gives other machine keys", err)
	}
	if a.BackupPassphrase != "5ab8506f2c902dc0ab0538c52cf2ef12504c66a7d4a431b53076b3ccde6ff683" { // computed apart from this code
		t.Error("the passphrase of a known key changed: every backup made so far would be lost")
	}
	if strings.Contains(fmt.Sprintf("%v %+v %#v %s", key, key, key, key), "0x1") || strings.Contains(fmt.Sprint(key), "pbrk") {
		t.Error("printing the key shows it")
	}
}

func TestOnlyTheRecoveryKeyOpensTheKeysAndSettings(t *testing.T) {
	key, machine := testKey(t)
	in := Bundle{Release: "1.2.3", Files: map[string][]byte{"/etc/paperboat/paperboat.env": []byte("PAPERBOAT_DOMAIN=boat.example.test\n"), "/var/lib/x/key": {0, 1, 2}}}
	sealed, err := machine.Lock(in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sealed), "example.test") {
		t.Fatal("the sealed form shows the settings")
	}
	out, err := key.Open(sealed)
	if err != nil || out.Release != in.Release || string(out.Files["/var/lib/x/key"]) != "\x00\x01\x02" || len(out.Files) != 2 {
		t.Fatalf("%+v %v", out.Release, err)
	}
	stranger, _ := testKey(t)
	if _, err := stranger.Open(sealed); !errors.Is(err, ErrWrongKey) {
		t.Errorf("another key: %v", err)
	}
	sealed[len(sealed)-1] ^= 1
	if _, err := key.Open(sealed); !errors.Is(err, ErrWrongKey) {
		t.Errorf("a changed bundle: %v", err)
	}
}

func TestLockRefusesWhatARestoreCouldNotUse(t *testing.T) {
	_, machine := testKey(t)
	for name, b := range map[string]Bundle{
		"no release":    {Files: map[string][]byte{"/a": nil}},
		"no files":      {Release: "1"},
		"relative path": {Release: "1", Files: map[string][]byte{"a": nil}},
		"path escapes":  {Release: "1", Files: map[string][]byte{"/etc/../a": nil}},
		"too large":     {Release: "1", Files: map[string][]byte{"/a": make([]byte, MaxBundleBytes)}},
	} {
		if _, err := machine.Lock(b); err == nil {
			t.Errorf("%s: locked", name)
		}
	}
}
